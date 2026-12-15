package connector

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"

	"teamspeak/pkg/tsquery"
)

// Login wie bei anderen Netzen: Server, Query-Port, Query-Login, Passwort, optional Sprach-Port oder
// virtuelle Server-ID und Anzeigename. Jede Anmeldung ist ein eigener UserLogin (mehrere Server
// möglich). Die Zugangsdaten stehen nur in den UserLogin-Metadaten der Bridge-DB, nie in Logs.
// Werte aus der Config sind nur Vorbelegung: Ein leeres optionales Feld nimmt den Standard, den die
// Beschreibung nennt (bridgev2 v0.24 kennt keine default_value im Feld).

const (
	loginFlowID     = "query"
	legacyLoginID   = "query" // alter Login aus der Config (network.address/user/password_file)
	defaultSSHPort  = 10022
	defaultVoice    = 9987
	rawQueryPort    = 10011
	probeTimeout    = 20 * time.Second
	stepIDInput     = "de.family-price.teamspeak.credentials"
	stepIDComplete  = "de.family-price.teamspeak.complete"
	fieldHost       = "host"
	fieldQueryPort  = "query_port"
	fieldUser       = "username"
	fieldPassword   = "password"
	fieldServerPort = "server_port"
	fieldServerID   = "server_id"
	fieldNickname   = "nickname"
)

// access: womit sich ein Login verbindet.
type access struct {
	Address    string // host:port der SSH-Query
	User       string
	Password   string
	HostKey    string // fest vorgegeben (nur Altlogin über network.host_key), sonst gemerkt je Adresse
	ServerPort int    // Sprach-Port des virtuellen Servers
	ServerID   int    // virtuelle Server-ID; > 0 hat Vorrang vor dem Port
	Nickname   string
}

func (a access) useArgs() []string {
	if a.ServerID > 0 {
		return []string{"sid", strconv.Itoa(a.ServerID)}
	}
	return []string{"port", strconv.Itoa(a.voicePort())}
}

func (a access) voicePort() int {
	if a.ServerPort > 0 {
		return a.ServerPort
	}
	return defaultVoice
}

func (a access) host() string {
	h, _, err := net.SplitHostPort(a.Address)
	if err != nil {
		return a.Address
	}
	return h
}

// access des Logins: aus den Metadaten, beim Altlogin aus der Config.
func (c *TSClient) access() (access, error) {
	cfg := &c.Main.Config
	if m := c.Meta; m != nil && m.Address != "" {
		if m.User == "" || m.Password == "" {
			return access{}, fmt.Errorf("Query-Login unvollständig, bitte neu anmelden")
		}
		nick := m.Nickname
		if nick == "" {
			nick = cfg.Nickname
		}
		return access{Address: m.Address, User: m.User, Password: m.Password,
			ServerPort: m.ServerPort, ServerID: m.ServerID, Nickname: nick}, nil
	}
	if err := cfg.ready(); err != nil {
		return access{}, err
	}
	pw, err := cfg.password()
	if err != nil {
		return access{}, err
	}
	return access{Address: cfg.Address, User: cfg.User, Password: pw, HostKey: cfg.HostKey,
		ServerPort: cfg.ServerPort, Nickname: cfg.Nickname}, nil
}

// fromConfig: Kommt der Login aus der Config (Altlogin)? Nur dann gilt network.voice_host.
func (c *TSClient) fromConfig() bool { return c.Meta == nil || c.Meta.Address == "" }

func (tc *TeamSpeakConnector) GetLoginFlows() []bridgev2.LoginFlow {
	return []bridgev2.LoginFlow{{
		Name:        "ServerQuery",
		Description: "Mit Server-Adresse und Query-Login (SSH-Query) anmelden",
		ID:          loginFlowID,
	}}
}

func (tc *TeamSpeakConnector) CreateLogin(ctx context.Context, user *bridgev2.User, flowID string) (bridgev2.LoginProcess, error) {
	if flowID != loginFlowID {
		return nil, fmt.Errorf("unbekannter Login-Weg %q", flowID)
	}
	return &queryLogin{user: user, main: tc}, nil
}

type queryLogin struct {
	user *bridgev2.User
	main *TeamSpeakConnector
}

var _ bridgev2.LoginProcessUserInput = (*queryLogin)(nil)

func (ql *queryLogin) Start(ctx context.Context) (*bridgev2.LoginStep, error) {
	return &bridgev2.LoginStep{
		Type:   bridgev2.LoginStepTypeUserInput,
		StepID: stepIDInput,
		Instructions: "Server und Query-Login des TeamSpeak-Servers (TS3 ab 3.3 oder TS6, SSH-Query). " +
			"Den Query-Login legt ein Admin an oder man selbst im TeamSpeak-Client (Extras → ServerQuery-Login). " +
			"Leere optionale Felder nehmen den genannten Standard.",
		UserInputParams: &bridgev2.LoginUserInputParams{Fields: ql.main.loginFields()},
	}, nil
}

// loginFields: Beschreibungen nennen die Vorbelegung aus der Config bzw. den Standard.
func (tc *TeamSpeakConnector) loginFields() []bridgev2.LoginInputDataField {
	cfg := &tc.Config
	host, port := "", strconv.Itoa(defaultSSHPort)
	if cfg.Address != "" {
		if h, p, err := net.SplitHostPort(cfg.Address); err == nil {
			host, port = h, p
		}
	}
	hostDesc := "Adresse des TeamSpeak-Servers, z. B. ts.example.org (optional mit :Query-Port)"
	if host != "" {
		hostDesc += ". Leer = " + host
	}
	voice := defaultVoice
	if cfg.ServerPort > 0 {
		voice = cfg.ServerPort
	}
	nick := cfg.Nickname
	if nick == "" {
		nick = "Matrix"
	}
	return []bridgev2.LoginInputDataField{
		{Type: bridgev2.LoginInputFieldTypeDomain, ID: fieldHost, Name: "Server", Description: hostDesc},
		{Type: bridgev2.LoginInputFieldTypeUsername, ID: fieldQueryPort, Name: "Query-Port (optional)",
			Description: "Port der SSH-Query. Leer = " + port + " (Standard 10022; 10011 ist die unverschlüsselte Raw-Query und geht nicht)",
			Pattern:     `^[0-9]{0,5}$`},
		{Type: bridgev2.LoginInputFieldTypeUsername, ID: fieldUser, Name: "Query-Benutzername",
			Description: "client_login_name des ServerQuery-Logins (nicht der Nickname im TeamSpeak)"},
		{Type: bridgev2.LoginInputFieldTypePassword, ID: fieldPassword, Name: "Query-Passwort",
			Description: "Passwort des ServerQuery-Logins"},
		{Type: bridgev2.LoginInputFieldTypeUsername, ID: fieldServerPort, Name: "Sprach-Port (optional)",
			Description: "Port, den man im TeamSpeak-Client angibt. Leer = " + strconv.Itoa(voice),
			Pattern:     `^[0-9]{0,5}$`},
		{Type: bridgev2.LoginInputFieldTypeUsername, ID: fieldServerID, Name: "Virtuelle Server-ID (optional)",
			Description: "Nur bei mehreren virtuellen Servern; hat Vorrang vor dem Sprach-Port. Leer = nach Port",
			Pattern:     `^[0-9]{0,5}$`},
		{Type: bridgev2.LoginInputFieldTypeUsername, ID: fieldNickname, Name: "Anzeigename (optional)",
			Description: "So heißt die Bridge im TeamSpeak. Leer = " + nick},
	}
}

func (ql *queryLogin) Cancel() {}

func (ql *queryLogin) SubmitUserInput(ctx context.Context, input map[string]string) (*bridgev2.LoginStep, error) {
	a, err := ql.main.parseLoginInput(input)
	if err != nil {
		return nil, mautrix.MInvalidParam.WithMessage(err.Error())
	}
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	res, err := probe(probeCtx, a, ql.main.limiter)
	if err != nil {
		return nil, friendlyLoginError(a, err)
	}
	meta := &UserLoginMetadata{
		Address:    a.Address,
		User:       a.User,
		Password:   a.Password,
		ServerPort: a.ServerPort,
		ServerID:   a.ServerID,
		Nickname:   a.Nickname,
		HostKeys:   map[string]string{a.Address: res.fingerprint},
	}
	remote := res.serverName
	if remote == "" {
		remote = a.host()
	}
	ul, err := ql.user.NewLogin(ctx, &database.UserLogin{
		ID:         loginIDFor(a),
		RemoteName: remote,
		Metadata:   meta,
	}, &bridgev2.NewLoginParams{DeleteOnConflict: true})
	if err != nil {
		return nil, mautrix.MUnknown.WithMessage("Login speichern fehlgeschlagen: %v", err)
	}
	go ul.Client.Connect(ul.Log.WithContext(ql.user.Bridge.BackgroundCtx))
	return &bridgev2.LoginStep{
		Type:         bridgev2.LoginStepTypeComplete,
		StepID:       stepIDComplete,
		Instructions: fmt.Sprintf("Mit %s verbunden. Die Kanäle erscheinen gleich als Räume.", remote),
		CompleteParams: &bridgev2.LoginCompleteParams{
			UserLoginID: ul.ID,
			UserLogin:   ul,
		},
	}, nil
}

// loginIDFor: Server + Benutzer (+ virtueller Server), damit derselbe Login neu anmeldet statt doppelt.
func loginIDFor(a access) networkid.UserLoginID {
	id := strings.ToLower(a.User) + "@" + strings.ToLower(a.Address)
	if a.ServerID > 0 {
		id += "/sid" + strconv.Itoa(a.ServerID)
	} else {
		id += "/" + strconv.Itoa(a.voicePort())
	}
	return networkid.UserLoginID(id)
}

// parseLoginInput prüft die Felder und füllt Standards ein. Im Bot-Chat steht "-" für leer.
func (tc *TeamSpeakConnector) parseLoginInput(in map[string]string) (access, error) {
	get := func(k string) string {
		v := strings.TrimSpace(in[k])
		if v == "-" {
			return ""
		}
		return v
	}
	cfg := &tc.Config
	var a access
	host := get(fieldHost)
	if host == "" && cfg.Address != "" {
		host = cfg.Address
	}
	host = strings.TrimPrefix(strings.TrimPrefix(host, "ssh://"), "ts3server://")
	host = strings.TrimRight(host, "/")
	if host == "" {
		return a, fmt.Errorf("Bitte die Server-Adresse angeben")
	}
	port := 0
	if h, p, err := net.SplitHostPort(host); err == nil {
		host = h
		if port, err = parsePort(p, "Query-Port"); err != nil {
			return a, err
		}
	} else if strings.Count(host, ":") == 1 {
		return a, fmt.Errorf("Server-Adresse %q verstehe ich nicht", host)
	}
	host = strings.Trim(host, "[]")
	if host == "" || strings.ContainsAny(host, " /?#@") {
		return a, fmt.Errorf("Server-Adresse %q verstehe ich nicht", host)
	}
	if p := get(fieldQueryPort); p != "" {
		var err error
		if port, err = parsePort(p, "Query-Port"); err != nil {
			return a, err
		}
	}
	if port == 0 {
		port = defaultSSHPort
		if cfg.Address != "" {
			if h, p, err := net.SplitHostPort(cfg.Address); err == nil && strings.EqualFold(h, host) {
				port, _ = strconv.Atoi(p)
			}
		}
	}
	if port == rawQueryPort {
		return a, fmt.Errorf("Port 10011 ist die unverschlüsselte Raw-Query. Die Bridge braucht die SSH-Query (Standard 10022)")
	}
	a.Address = net.JoinHostPort(host, strconv.Itoa(port))
	if a.User = get(fieldUser); a.User == "" {
		return a, fmt.Errorf("Bitte den Query-Benutzernamen angeben")
	}
	if a.Password = in[fieldPassword]; strings.TrimSpace(a.Password) == "" {
		return a, fmt.Errorf("Bitte das Query-Passwort angeben")
	}
	if p := get(fieldServerPort); p != "" {
		var err error
		if a.ServerPort, err = parsePort(p, "Sprach-Port"); err != nil {
			return a, err
		}
	} else if cfg.ServerPort > 0 {
		a.ServerPort = cfg.ServerPort
	}
	if s := get(fieldServerID); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 {
			return a, fmt.Errorf("Virtuelle Server-ID %q ist keine Zahl", s)
		}
		a.ServerID = n
	}
	a.Nickname = get(fieldNickname)
	if strings.ContainsAny(a.Nickname, "\r\n") || len([]rune(a.Nickname)) > 30 {
		return a, fmt.Errorf("Anzeigename höchstens 30 Zeichen, eine Zeile")
	}
	return a, nil
}

func parsePort(s, what string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 || n > 65535 {
		return 0, fmt.Errorf("%s %q ist keine gültige Portnummer", what, s)
	}
	return n, nil
}

type probeResult struct {
	serverName  string
	fingerprint string
}

// probe: einmal verbinden, anmelden, virtuellen Server wählen, Namen lesen, wieder trennen.
func probe(ctx context.Context, a access, limiter *tsquery.Limiter) (probeResult, error) {
	var res probeResult
	conn, err := tsquery.DialSSH(ctx, tsquery.SSHOptions{
		Addr:      a.Address,
		User:      a.User,
		Password:  a.Password,
		Timeout:   10 * time.Second,
		OnHostKey: func(fp string) { res.fingerprint = fp },
	}, limiter, nil)
	if err != nil {
		return res, err
	}
	defer conn.Close()
	if _, err := conn.Run(ctx, "use", a.useArgs()...); err != nil {
		return res, &useError{err: err, a: a}
	}
	if recs, err := conn.Run(ctx, "serverinfo"); err == nil && len(recs) > 0 {
		res.serverName = recs[0]["virtualserver_name"]
	}
	return res, nil
}

// retryAfter: Sperre des Servers nach Fehlanmeldungen ("ssh: disconnect, reason 11: you may retry in 588 seconds").
func retryAfter(msg string) int {
	_, rest, ok := strings.Cut(msg, "retry in ")
	if !ok {
		return 0
	}
	n, _ := strconv.Atoi(strings.Fields(rest + " ")[0])
	return n
}

type useError struct {
	err error
	a   access
}

func (e *useError) Error() string { return "use: " + e.err.Error() }
func (e *useError) Unwrap() error { return e.err }

// Fehlercodes für die App (Provisioning-API reicht RespError mit Text durch, alles andere wird zu
// "Internal error"). Der Text ist ein Satz, was zu tun ist, und enthält nie das Passwort.
var (
	errWrongLogin    = mautrix.RespError{ErrCode: "M_FORBIDDEN", StatusCode: 403}
	errConnectFailed = mautrix.RespError{ErrCode: "DE.FAMILY_PRICE.TEAMSPEAK.CONNECT_FAILED", StatusCode: 400}
)

// friendlyLoginError: ein Satz, was zu tun ist. Enthält nie das Passwort.
func friendlyLoginError(a access, err error) mautrix.RespError {
	msg := err.Error()
	var ue *useError
	var tsErr *tsquery.Error
	var dnsErr *net.DNSError
	fail := errConnectFailed.WithMessage
	switch {
	case errors.As(err, &ue):
		what := fmt.Sprintf("mit Sprach-Port %d", a.voicePort())
		if a.ServerID > 0 {
			what = fmt.Sprintf("mit ID %d", a.ServerID)
		}
		if errors.As(err, &tsErr) && tsErr.ID == 2568 {
			return errWrongLogin.WithMessage("Angemeldet, aber der Query-Login darf den virtuellen Server %s nicht betreten", what)
		}
		return fail("Angemeldet, aber einen virtuellen Server %s gibt es dort nicht. Sprach-Port oder Server-ID prüfen", what)
	case errors.As(err, &dnsErr):
		return fail("Die Server-Adresse %s ist unbekannt", a.host())
	case strings.Contains(msg, "unable to authenticate"):
		return errWrongLogin.WithMessage("Query-Benutzername oder Passwort falsch (gemeint ist der ServerQuery-Login, nicht der TeamSpeak-Nickname)")
	case strings.Contains(msg, "connection refused"):
		return fail("Unter %s nimmt niemand an. Ist die SSH-Query des Servers an (TS6: TSSERVER_QUERY_SSH_ENABLED=1) und der Port offen?", a.Address)
	case strings.Contains(msg, "i/o timeout"), strings.Contains(msg, "deadline exceeded"), strings.Contains(msg, "no route to host"):
		return fail("%s antwortet nicht. Port in der Firewall offen und die SSH-Query an?", a.Address)
	case retryAfter(msg) > 0:
		return fail("Der Server lässt nach Fehlversuchen von hier erst in %d Minuten wieder eine Anmeldung zu. Dann Benutzername und Passwort noch einmal prüfen", (retryAfter(msg)+59)/60)
	case strings.Contains(msg, "banned"), strings.Contains(msg, "flooding"):
		return fail("Der Server sperrt Query-Verbindungen von hier gerade (zu viele Versuche). In ein paar Minuten noch einmal, oder die IP der Bridge auf die Query-Allowlist setzen")
	case strings.Contains(msg, "ssh:"):
		return fail("Unter %s läuft keine SSH-Query. Port prüfen (Standard 10022)", a.Address)
	}
	return fail("Verbindung zu %s fehlgeschlagen: %v", a.Address, err)
}
