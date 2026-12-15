package connector

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/id"

	"teamspeak/pkg/tsquery"
)

// TeamSpeakConnector ist der NetworkConnector: Text zwischen einem TeamSpeak-Server (SSH-Query) und Matrix.
type TeamSpeakConnector struct {
	Bridge  *bridgev2.Bridge
	Config  Config
	limiter *tsquery.Limiter
}

var _ bridgev2.NetworkConnector = (*TeamSpeakConnector)(nil)

// UserLoginMetadata liegt in der Tabelle user_login. Keine Geheimnisse: das Passwort bleibt in der Datei.
type UserLoginMetadata struct {
	// HostKeys: je Adresse der beim ersten Verbinden gesehene SSH-Fingerabdruck (wenn network.host_key
	// leer ist). Je Adresse, damit ein Umzug auf einen anderen Server nicht an der Prüfung scheitert.
	HostKeys map[string]string `json:"host_keys,omitempty"`
}

const (
	loginFlowID = "query"
	loginID     = networkid.UserLoginID("query")
)

// logoMXC: TeamSpeak-Logo (assets/networks/teamspeak.png der App, als @teamspeakbot hochgeladen).
// Symbol des Space und Avatar der Kanal- und Server-Chat-Räume; Direktchats zeigen die Person.
const logoMXC id.ContentURIString = "mxc://family-price.de/TlWAbuwWGPoiSenNIWVEhwVb"

// logoAvatar: fertige mxc, nichts hochzuladen. Die ID ändert sich mit der mxc, damit ein neues Logo
// beim nächsten Resync in alle Räume geht. Der Hash darf nicht leer sein: bridgev2 hält einen leeren
// Hash für "unverändert", wenn der Raum noch keinen Avatar hat, und sendet dann kein m.room.avatar.
func logoAvatar() *bridgev2.Avatar {
	hash := sha256.Sum256([]byte(logoMXC))
	return &bridgev2.Avatar{ID: networkid.AvatarID("logo-" + hex.EncodeToString(hash[:8])), MXC: logoMXC, Hash: hash}
}

func (tc *TeamSpeakConnector) GetName() bridgev2.BridgeName {
	return bridgev2.BridgeName{
		DisplayName:          "TeamSpeak",
		NetworkURL:           "https://teamspeak.com",
		NetworkIcon:          logoMXC,
		NetworkID:            "teamspeak",
		BeeperBridgeType:     "teamspeak",
		DefaultPort:          29341,
		DefaultCommandPrefix: "!ts",
	}
}

func (tc *TeamSpeakConnector) Init(bridge *bridgev2.Bridge) {
	tc.Bridge = bridge
	tc.Config.applyDefaults()
	tc.limiter = &tsquery.Limiter{Gap: time.Duration(tc.Config.CommandGapMS) * time.Millisecond}
}

func (tc *TeamSpeakConnector) Start(ctx context.Context) error {
	if err := tc.Config.ready(); err != nil {
		tc.Bridge.Log.Warn().Err(err).Msg("TeamSpeak-Zugang unvollständig: die Bridge verbindet nicht")
		return nil
	}
	if tc.Config.MatrixUser != "" {
		go tc.autoLogin()
	}
	return nil
}

// autoLogin legt für network.matrix_user die Verbindung an, falls es sie noch nicht gibt. Läuft kurz
// nach dem Start, wenn StartLogins vorhandene Logins schon verbunden hat.
func (tc *TeamSpeakConnector) autoLogin() {
	time.Sleep(5 * time.Second)
	ctx := tc.Bridge.BackgroundCtx
	log := tc.Bridge.Log.With().Str("component", "auto_login").Logger()
	user, err := tc.Bridge.GetUserByMXID(ctx, id.UserID(tc.Config.MatrixUser))
	if err != nil {
		log.Err(err).Msg("Matrix-Nutzer nicht gefunden")
		return
	}
	if len(user.GetUserLogins()) > 0 {
		return
	}
	ul, err := tc.newLogin(ctx, user)
	if err != nil {
		log.Err(err).Msg("Login anlegen fehlgeschlagen")
		return
	}
	log.Info().Str("user", tc.Config.MatrixUser).Msg("TeamSpeak-Verbindung für den Matrix-Nutzer angelegt")
	go ul.Client.Connect(ul.Log.WithContext(ctx))
}

func (tc *TeamSpeakConnector) newLogin(ctx context.Context, user *bridgev2.User) (*bridgev2.UserLogin, error) {
	return user.NewLogin(ctx, &database.UserLogin{
		ID:         loginID,
		RemoteName: fmt.Sprintf("%s@%s", tc.Config.User, tc.Config.Address),
		Metadata:   &UserLoginMetadata{},
	}, &bridgev2.NewLoginParams{DeleteOnConflict: true})
}

func (tc *TeamSpeakConnector) GetCapabilities() *bridgev2.NetworkGeneralCapabilities {
	return &bridgev2.NetworkGeneralCapabilities{}
}

func (tc *TeamSpeakConnector) GetBridgeInfoVersion() (info, capabilities int) {
	return 1, 1
}

func (tc *TeamSpeakConnector) GetDBMetaTypes() database.MetaTypes {
	return database.MetaTypes{
		UserLogin: func() any { return &UserLoginMetadata{} },
		Portal:    func() any { return &PortalMetadata{} },
	}
}

func (tc *TeamSpeakConnector) GetLoginFlows() []bridgev2.LoginFlow {
	return []bridgev2.LoginFlow{{
		Name:        "ServerQuery",
		Description: "Mit dem Query-Login aus der Config der Bridge verbinden",
		ID:          loginFlowID,
	}}
}

func (tc *TeamSpeakConnector) CreateLogin(ctx context.Context, user *bridgev2.User, flowID string) (bridgev2.LoginProcess, error) {
	if flowID != loginFlowID {
		return nil, fmt.Errorf("unbekannter Login-Weg %q", flowID)
	}
	return &queryLogin{user: user, main: tc}, nil
}

func (tc *TeamSpeakConnector) LoadUserLogin(ctx context.Context, login *bridgev2.UserLogin) error {
	meta, ok := login.Metadata.(*UserLoginMetadata)
	if !ok || meta == nil {
		meta = &UserLoginMetadata{}
		login.Metadata = meta
	}
	if old, ok := login.Client.(*TSClient); ok && old != nil {
		old.Disconnect()
	}
	login.Client = newTSClient(tc, login, meta)
	return nil
}

// queryLogin: Das Passwort steht in einer Datei auf dem Server, nie im Chat. "login" verbindet nur.
type queryLogin struct {
	user *bridgev2.User
	main *TeamSpeakConnector
}

var _ bridgev2.LoginProcess = (*queryLogin)(nil)

func (ql *queryLogin) Start(ctx context.Context) (*bridgev2.LoginStep, error) {
	cfg := &ql.main.Config
	if cfg.MatrixUser != "" && string(ql.user.MXID) != cfg.MatrixUser {
		return nil, fmt.Errorf("Diese Bridge ist für %s eingerichtet", cfg.MatrixUser)
	}
	if err := cfg.ready(); err != nil {
		return nil, fmt.Errorf("Der Query-Zugang ist auf dem Server noch nicht eingerichtet (%v)", err)
	}
	ul, err := ql.main.newLogin(ctx, ql.user)
	if err != nil {
		return nil, fmt.Errorf("Login speichern fehlgeschlagen: %w", err)
	}
	go ul.Client.Connect(ul.Log.WithContext(ql.user.Bridge.BackgroundCtx))
	return &bridgev2.LoginStep{
		Type:         bridgev2.LoginStepTypeComplete,
		StepID:       "de.family-price.teamspeak.complete",
		Instructions: fmt.Sprintf("Verbinde mit %s. Die Kanäle erscheinen gleich als Räume.", cfg.Address),
		CompleteParams: &bridgev2.LoginCompleteParams{
			UserLoginID: ul.ID,
			UserLogin:   ul,
		},
	}, nil
}

func (ql *queryLogin) Cancel() {}
