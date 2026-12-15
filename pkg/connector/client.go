package connector

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/util/ptr"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/bridgev2/status"
	"maunium.net/go/mautrix/event"

	"teamspeak/pkg/tsquery"
)

// TSClient ist der NetworkAPI des einen Logins. Er hält eine Hauptverbindung (Server-Chat, private
// Nachrichten, Kanal-Ereignisse) und je gespiegeltem Kanal eine eigene Query-Verbindung: ServerQuery
// bekommt Kanal-Chat nur aus dem Kanal, in dem der Query-Client gerade sitzt, und schreibt auch nur dorthin.
type TSClient struct {
	Main      *TeamSpeakConnector
	UserLogin *bridgev2.UserLogin
	Meta      *UserLoginMetadata
	log       zerolog.Logger

	// dial ist für Tests austauschbar.
	dial func(ctx context.Context, notify func(tsquery.Notification)) (*tsquery.Conn, error)

	stopMu sync.Mutex
	stop   context.CancelFunc

	mu         sync.Mutex
	main       *tsquery.Conn
	serverID   string
	serverName string
	voicePort  int             // virtualserver_port aus serverinfo (für den Join-Link)
	ownUID     string          // UID des Query-Logins (bei einem selbst angelegten Login die eigene)
	ownClients map[string]bool // Client-IDs der eigenen Query-Verbindungen (Echo filtern)
	channels   map[int]channelInfo
	sessions   map[int]*channelSession
	nicks      map[string]string // UID → letzter Nickname

	connected atomic.Bool
	msgSeq    atomic.Uint64
}

type channelInfo struct {
	ID     int
	Parent int
	Name   string
	Topic  string
}

type channelSession struct {
	cid    int
	cancel context.CancelFunc
	mu     sync.Mutex
	conn   *tsquery.Conn
	clid   string
}

var _ bridgev2.NetworkAPI = (*TSClient)(nil)

const keepaliveEvery = 3 * time.Minute

func newTSClient(tc *TeamSpeakConnector, login *bridgev2.UserLogin, meta *UserLoginMetadata) *TSClient {
	c := &TSClient{
		Main:       tc,
		UserLogin:  login,
		Meta:       meta,
		log:        login.Log.With().Str("component", "teamspeak").Logger(),
		ownClients: map[string]bool{},
		channels:   map[int]channelInfo{},
		sessions:   map[int]*channelSession{},
		nicks:      map[string]string{},
	}
	c.dial = c.dialSSH
	return c
}

func (c *TSClient) dialSSH(ctx context.Context, notify func(tsquery.Notification)) (*tsquery.Conn, error) {
	a, err := c.access()
	if err != nil {
		return nil, err
	}
	addr := a.Address
	hostKey := a.HostKey
	c.mu.Lock()
	if hostKey == "" {
		hostKey = c.Meta.HostKeys[addr]
	}
	c.mu.Unlock()
	return tsquery.DialSSH(ctx, tsquery.SSHOptions{
		Addr:     addr,
		User:     a.User,
		Password: a.Password,
		HostKey:  hostKey,
		OnHostKey: func(fp string) {
			if hostKey != "" {
				return
			}
			c.mu.Lock()
			known := c.Meta.HostKeys[addr] != ""
			if !known {
				if c.Meta.HostKeys == nil {
					c.Meta.HostKeys = map[string]string{}
				}
				c.Meta.HostKeys[addr] = fp
			}
			c.mu.Unlock()
			if !known {
				c.log.Info().Str("address", addr).Str("fingerprint", fp).Msg("SSH-Schlüssel des TeamSpeak-Servers gemerkt")
				if err := c.UserLogin.Save(context.Background()); err != nil {
					c.log.Err(err).Msg("SSH-Schlüssel speichern fehlgeschlagen")
				}
			}
		},
	}, c.Main.limiter, notify)
}

// Connect startet die Hauptverbindung im Hintergrund (mit Wiederholung).
func (c *TSClient) Connect(ctx context.Context) {
	if _, err := c.access(); err != nil {
		c.UserLogin.BridgeState.Send(status.BridgeState{
			StateEvent: status.StateBadCredentials,
			Error:      "teamspeak-not-configured",
			Message:    err.Error(),
		})
		return
	}
	runCtx, stop := context.WithCancel(c.UserLogin.Bridge.BackgroundCtx)
	c.stopMu.Lock()
	if c.stop != nil {
		c.stop()
	}
	c.stop = stop
	c.stopMu.Unlock()
	c.UserLogin.BridgeState.Send(status.BridgeState{StateEvent: status.StateConnecting})
	go c.runMain(runCtx)
}

func (c *TSClient) Disconnect() {
	c.stopMu.Lock()
	if c.stop != nil {
		c.stop()
		c.stop = nil
	}
	c.stopMu.Unlock()
}

func (c *TSClient) IsLoggedIn() bool {
	_, err := c.access()
	return err == nil
}

func (c *TSClient) LogoutRemote(ctx context.Context) { c.Disconnect() }

// backoffLoop ruft once immer wieder auf: 5 s, verdoppelt bis 5 min, zurück auf 5 s nach einer Stunde Laufzeit.
// Bei einem geänderten SSH-Schlüssel hört sie auf.
func backoffLoop(ctx context.Context, log zerolog.Logger, what string, once func(ctx context.Context) error) {
	const minB, maxB = 5 * time.Second, 5 * time.Minute
	backoff := minB
	for ctx.Err() == nil {
		started := time.Now()
		err := once(ctx)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, tsquery.ErrHostKeyMismatch) {
			log.Error().Err(err).Str("conn", what).Msg("Abbruch: SSH-Schlüssel stimmt nicht")
			return
		}
		if time.Since(started) > time.Hour {
			backoff = minB
		}
		log.Warn().Err(err).Str("conn", what).Dur("retry_in", backoff).Msg("TeamSpeak-Verbindung getrennt")
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > maxB {
			backoff = maxB
		}
	}
}

func (c *TSClient) runMain(ctx context.Context) {
	backoffLoop(ctx, c.log, "main", func(ctx context.Context) error {
		err := c.mainOnce(ctx)
		state := status.BridgeState{StateEvent: status.StateTransientDisconnect, Error: "teamspeak-disconnected"}
		if err != nil {
			state.Message = err.Error()
		}
		if errors.Is(err, tsquery.ErrHostKeyMismatch) {
			state.StateEvent = status.StateUnknownError
			state.Error = "teamspeak-host-key"
		}
		if ctx.Err() == nil {
			c.connected.Store(false)
			c.UserLogin.BridgeState.Send(state)
		}
		return err
	})
	c.stopAllSessions()
}

// setup: virtuellen Server wählen, Nickname setzen (bei Kollision mit Nummer), whoami.
func (c *TSClient) setup(ctx context.Context, conn *tsquery.Conn) (tsquery.Record, error) {
	a, err := c.access()
	if err != nil {
		return nil, err
	}
	nick := a.Nickname
	if nick == "" {
		nick = "Matrix"
	}
	if _, err := conn.Run(ctx, "use", a.useArgs()...); err != nil {
		return nil, fmt.Errorf("use %s: %w", strings.Join(a.useArgs(), "="), err)
	}
	for i := 0; i < 5; i++ {
		name := nick
		if i > 0 {
			name = fmt.Sprintf("%s (%d)", nick, i+1)
		}
		_, err := conn.Run(ctx, "clientupdate", "client_nickname", name)
		if err == nil || !tsquery.IsCode(err, tsquery.ErrNicknameInUse) {
			if err != nil {
				c.log.Warn().Err(err).Msg("Nickname setzen fehlgeschlagen")
			}
			break
		}
	}
	recs, err := conn.Run(ctx, "whoami")
	if err != nil || len(recs) == 0 {
		return nil, fmt.Errorf("whoami: %w", err)
	}
	return recs[0], nil
}

func (c *TSClient) mainOnce(ctx context.Context) error {
	conn, err := c.dial(ctx, c.onNotify(0))
	if err != nil {
		return err
	}
	defer conn.Close()
	who, err := c.setup(ctx, conn)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.main = conn
	c.serverID = who["virtualserver_id"]
	c.ownUID = who["client_unique_identifier"]
	c.ownClients[who["client_id"]] = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.ownClients, who["client_id"])
		c.mu.Unlock()
	}()

	if recs, err := conn.Run(ctx, "serverinfo"); err == nil && len(recs) > 0 {
		name := recs[0]["virtualserver_name"]
		vport, _ := strconv.Atoi(recs[0]["virtualserver_port"])
		c.mu.Lock()
		c.serverName = name
		if vport > 0 {
			c.voicePort = vport
		}
		c.mu.Unlock()
		// Der Space der Bridge heißt nach dem Login: den Servernamen statt user@adresse zeigen.
		if name != "" && c.UserLogin.RemoteName != name {
			c.UserLogin.RemoteName = name
			if err := c.UserLogin.Save(ctx); err != nil {
				c.log.Warn().Err(err).Msg("Servername am Login nicht gespeichert")
			}
		}
	}
	for _, reg := range [][]string{
		{"event", "textserver"},
		{"event", "textprivate"},
		{"event", "channel", "id", "0"},
	} {
		if _, err := conn.Run(ctx, "servernotifyregister", reg...); err != nil {
			c.log.Warn().Err(err).Strs("register", reg).Msg("Ereignis nicht abonniert")
		}
	}
	c.connected.Store(true)
	c.UserLogin.BridgeState.Send(status.BridgeState{StateEvent: status.StateConnected})
	c.log.Info().Str("server", c.serverName).Msg("Mit TeamSpeak verbunden")

	c.queueResync(portalServer)
	if err := c.syncChannels(ctx, conn); err != nil {
		c.log.Warn().Err(err).Msg("Kanalliste nicht geladen")
	}

	t := time.NewTicker(keepaliveEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-conn.Done():
			c.mu.Lock()
			c.main = nil
			c.mu.Unlock()
			return conn.Err()
		case <-t.C:
			if _, err := conn.Run(ctx, "whoami"); err != nil {
				return err
			}
		}
	}
}

// syncChannels lädt die Kanäle, legt Räume an und startet die Kanal-Verbindungen.
func (c *TSClient) syncChannels(ctx context.Context, conn *tsquery.Conn) error {
	recs, err := conn.Run(ctx, "channellist", "-topic", tsquery.Flag)
	if err != nil {
		return err
	}
	var want []channelInfo
	c.mu.Lock()
	for _, r := range recs {
		cid, err := strconv.Atoi(r["cid"])
		if err != nil {
			continue
		}
		pid, _ := strconv.Atoi(r["pid"])
		ch := channelInfo{ID: cid, Parent: pid, Name: r["channel_name"], Topic: r["channel_topic"]}
		c.channels[cid] = ch
		if c.Main.Config.wantsChannel(r["cid"], ch.Name) {
			want = append(want, ch)
		}
	}
	c.mu.Unlock()
	if len(want) > c.Main.Config.MaxChannels {
		c.log.Warn().Int("channels", len(want)).Int("max", c.Main.Config.MaxChannels).
			Msg("Mehr Kanäle als max_channels, der Rest bleibt außen vor")
		want = want[:c.Main.Config.MaxChannels]
	}
	for _, ch := range want {
		c.queueResync(channelPortalID(ch.ID))
		c.startSession(ch.ID)
	}
	return nil
}

func (c *TSClient) startSession(cid int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.sessions[cid]; ok {
		return
	}
	c.stopMu.Lock()
	running := c.stop != nil
	c.stopMu.Unlock()
	if !running {
		return
	}
	ctx, cancel := context.WithCancel(c.UserLogin.Bridge.BackgroundCtx)
	s := &channelSession{cid: cid, cancel: cancel}
	c.sessions[cid] = s
	go backoffLoop(ctx, c.log, "channel:"+strconv.Itoa(cid), func(ctx context.Context) error {
		return c.sessionOnce(ctx, s)
	})
}

func (c *TSClient) stopSession(cid int) {
	c.mu.Lock()
	s := c.sessions[cid]
	delete(c.sessions, cid)
	c.mu.Unlock()
	if s != nil {
		s.cancel()
	}
}

func (c *TSClient) stopAllSessions() {
	c.mu.Lock()
	sessions := c.sessions
	c.sessions = map[int]*channelSession{}
	c.mu.Unlock()
	for _, s := range sessions {
		s.cancel()
	}
}

// sessionOnce: eine Verbindung, die im Kanal sitzt und dessen Chat liest und schreibt.
func (c *TSClient) sessionOnce(ctx context.Context, s *channelSession) error {
	conn, err := c.dial(ctx, c.onNotify(s.cid))
	if err != nil {
		return err
	}
	defer conn.Close()
	c.mu.Lock()
	name := c.channels[s.cid].Name
	c.mu.Unlock()
	who, err := c.setup(ctx, conn)
	if err != nil {
		return err
	}
	clid := who["client_id"]
	c.mu.Lock()
	c.ownClients[clid] = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.ownClients, clid)
		c.mu.Unlock()
	}()
	if err := c.moveInto(ctx, conn, clid, s.cid, who["client_channel_id"]); err != nil {
		return fmt.Errorf("in Kanal %q wechseln: %w", name, err)
	}
	if _, err := conn.Run(ctx, "servernotifyregister", "event", "textchannel", "id", strconv.Itoa(s.cid)); err != nil {
		return fmt.Errorf("textchannel abonnieren: %w", err)
	}
	if _, err := conn.Run(ctx, "servernotifyregister", "event", "textprivate"); err != nil {
		c.log.Debug().Err(err).Msg("textprivate in der Kanal-Verbindung nicht abonniert")
	}
	s.mu.Lock()
	s.conn, s.clid = conn, clid
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.conn, s.clid = nil, ""
		s.mu.Unlock()
	}()
	c.log.Debug().Int("cid", s.cid).Str("channel", name).Msg("Kanal-Verbindung steht")

	t := time.NewTicker(keepaliveEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-conn.Done():
			return conn.Err()
		case <-t.C:
			// Wurde der Query-Client verschoben (z. B. von einem Admin), zurück in den Kanal.
			recs, err := conn.Run(ctx, "whoami")
			if err != nil {
				return err
			}
			if len(recs) > 0 {
				if err := c.moveInto(ctx, conn, clid, s.cid, recs[0]["client_channel_id"]); err != nil {
					return err
				}
			}
		}
	}
}

func (c *TSClient) moveInto(ctx context.Context, conn *tsquery.Conn, clid string, cid int, current string) error {
	if current == strconv.Itoa(cid) {
		return nil
	}
	_, err := conn.Run(ctx, "clientmove", "clid", clid, "cid", strconv.Itoa(cid))
	if tsquery.IsCode(err, tsquery.ErrAlreadyMember) {
		return nil
	}
	return err
}

// onNotify verarbeitet Ereignisse einer Verbindung; cid ist der Kanal der Verbindung (0 = Hauptverbindung).
func (c *TSClient) onNotify(cid int) func(tsquery.Notification) {
	return func(n tsquery.Notification) {
		switch n.Name {
		case "notifytextmessage":
			c.handleText(cid, n.Data)
		case "notifychanneledited", "notifychanneldescriptionchanged":
			if cid == 0 {
				go c.refreshChannel(n.Data["cid"])
			}
		case "notifychannelcreated":
			if cid == 0 {
				go c.channelCreated(n.Data)
			}
		case "notifychanneldeleted":
			if cid == 0 {
				if id, err := strconv.Atoi(n.Data["cid"]); err == nil {
					c.stopSession(id)
				}
			}
		}
	}
}

func (c *TSClient) handleText(connCID int, d tsquery.Record) {
	invokerID, uid, nick := d["invokerid"], d["invokeruid"], d["invokername"]
	c.mu.Lock()
	own := c.ownClients[invokerID]
	isMe := uid != "" && uid == c.ownUID
	if uid != "" && nick != "" {
		c.nicks[uid] = nick
	}
	c.mu.Unlock()
	if own {
		return // eigenes Echo
	}
	text := strings.TrimSpace(BBCodeToText(d["msg"]))
	if text == "" || uid == "" {
		return
	}
	var portal networkid.PortalID
	switch d["targetmode"] {
	case "1":
		if isMe {
			return // private Nachricht vom eigenen Client an die Query: nicht spiegeln
		}
		portal = dmPortalID(GhostID(uid))
	case "2":
		if connCID == 0 {
			return
		}
		portal = channelPortalID(connCID)
	case "3":
		if connCID != 0 {
			return // Server-Chat nur über die Hauptverbindung
		}
		portal = portalServer
	default:
		return
	}
	ghost := GhostID(uid)
	if !isMe {
		// Nicht im Lese-Goroutine der Verbindung blockieren (sonst laufen Befehle in den Timeout).
		go c.ensureGhostName(ghost, nick)
	}
	sender := bridgev2.EventSender{Sender: ghost}
	if isMe {
		sender = bridgev2.EventSender{IsFromMe: true, Sender: ghost}
	}
	now := time.Now()
	c.UserLogin.QueueRemoteEvent(&simplevent.Message[string]{
		EventMeta: simplevent.EventMeta{
			Type:         bridgev2.RemoteEventMessage,
			PortalKey:    c.portalKey(portal),
			Sender:       sender,
			CreatePortal: true,
			Timestamp:    now,
		},
		ID:                 networkid.MessageID(fmt.Sprintf("ts-%d-%d", now.UnixNano(), c.msgSeq.Add(1))),
		Data:               text,
		ConvertMessageFunc: convertText,
	})
}

func convertText(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, text string) (*bridgev2.ConvertedMessage, error) {
	return &bridgev2.ConvertedMessage{Parts: []*bridgev2.ConvertedMessagePart{{
		Type:    event.EventMessage,
		Content: &event.MessageEventContent{MsgType: event.MsgText, Body: text},
	}}}, nil
}

// ensureGhostName hält den Namen des Ghosts beim aktuellen Nickname.
func (c *TSClient) ensureGhostName(id networkid.UserID, nick string) {
	if nick == "" {
		return
	}
	ctx := c.UserLogin.Bridge.BackgroundCtx
	ghost, err := c.UserLogin.Bridge.GetGhostByID(ctx, id)
	if err != nil || ghost.Name == nick {
		return
	}
	ghost.UpdateInfo(ctx, c.userInfo(id, nick))
}

func (c *TSClient) userInfo(id networkid.UserID, nick string) *bridgev2.UserInfo {
	uid, _ := UIDFromGhost(id)
	if nick == "" {
		nick = uid
	}
	return &bridgev2.UserInfo{
		Name:        ptr.Ptr(nick),
		Identifiers: []string{"teamspeak:" + uid},
	}
}

func (c *TSClient) refreshChannel(cidStr string) {
	cid, err := strconv.Atoi(cidStr)
	if err != nil {
		return
	}
	c.mu.Lock()
	conn := c.main
	c.mu.Unlock()
	if conn == nil {
		return
	}
	ctx := c.UserLogin.Bridge.BackgroundCtx
	recs, err := conn.Run(ctx, "channelinfo", "cid", cidStr)
	if err != nil || len(recs) == 0 {
		return
	}
	c.mu.Lock()
	pid, _ := strconv.Atoi(recs[0]["pid"])
	ch := channelInfo{ID: cid, Parent: pid, Name: recs[0]["channel_name"], Topic: recs[0]["channel_topic"]}
	c.channels[cid] = ch
	_, mirrored := c.sessions[cid]
	c.mu.Unlock()
	if mirrored {
		c.queueResync(channelPortalID(cid))
	}
}

func (c *TSClient) channelCreated(d tsquery.Record) {
	cid, err := strconv.Atoi(d["cid"])
	if err != nil {
		return
	}
	c.mu.Lock()
	pid, _ := strconv.Atoi(d["cpid"])
	c.channels[cid] = channelInfo{ID: cid, Parent: pid, Name: d["channel_name"], Topic: d["channel_topic"]}
	n := len(c.sessions)
	c.mu.Unlock()
	if !c.Main.Config.wantsChannel(d["cid"], d["channel_name"]) || n >= c.Main.Config.MaxChannels {
		return
	}
	c.queueResync(channelPortalID(cid))
	c.startSession(cid)
}

func (c *TSClient) portalKey(id networkid.PortalID) networkid.PortalKey {
	return networkid.PortalKey{ID: id, Receiver: c.UserLogin.ID}
}

func (c *TSClient) queueResync(id networkid.PortalID) {
	info, err := c.chatInfo(id)
	if err != nil {
		return
	}
	c.UserLogin.QueueRemoteEvent(&simplevent.ChatResync{
		EventMeta: simplevent.EventMeta{
			Type:         bridgev2.RemoteEventChatResync,
			PortalKey:    c.portalKey(id),
			CreatePortal: true,
			Timestamp:    time.Now(),
		},
		ChatInfo: info,
	})
	c.queueJoinLink(id)
}

func (c *TSClient) chatInfo(id networkid.PortalID) (*bridgev2.ChatInfo, error) {
	kind, cid, ghost := portalKind(id)
	me := bridgev2.ChatMember{EventSender: bridgev2.EventSender{IsFromMe: true}, Membership: event.MembershipJoin}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch kind {
	case "server":
		name := c.serverName
		if name == "" {
			name = "TeamSpeak"
		}
		return &bridgev2.ChatInfo{
			Name:    ptr.Ptr(name),
			Topic:   ptr.Ptr("Server-Chat von " + name),
			Avatar:  logoAvatar(),
			Type:    ptr.Ptr(database.RoomTypeDefault),
			Members: &bridgev2.ChatMemberList{Members: []bridgev2.ChatMember{me}},
		}, nil
	case "channel":
		ch, ok := c.channels[cid]
		if !ok {
			return nil, fmt.Errorf("Kanal %d unbekannt", cid)
		}
		name := ch.Name
		if isSpacer(name) {
			name = spacerTitle(name)
		}
		return &bridgev2.ChatInfo{
			Name:    ptr.Ptr(name),
			Topic:   ptr.Ptr(ch.Topic),
			Avatar:  logoAvatar(),
			Type:    ptr.Ptr(database.RoomTypeDefault),
			Members: &bridgev2.ChatMemberList{Members: []bridgev2.ChatMember{me}},
		}, nil
	case "dm":
		uid, _ := UIDFromGhost(ghost)
		return &bridgev2.ChatInfo{
			Type: ptr.Ptr(database.RoomTypeDM),
			Members: &bridgev2.ChatMemberList{
				IsFull:      true,
				OtherUserID: ghost,
				Members: []bridgev2.ChatMember{me, {
					EventSender: bridgev2.EventSender{Sender: ghost},
					Membership:  event.MembershipJoin,
					UserInfo:    c.userInfoLocked(ghost, c.nicks[uid]),
				}},
			},
		}, nil
	}
	return nil, fmt.Errorf("unbekannter Chat %q", id)
}

// userInfoLocked: wie userInfo, für Aufrufer, die c.mu halten (userInfo selbst sperrt nicht).
func (c *TSClient) userInfoLocked(id networkid.UserID, nick string) *bridgev2.UserInfo {
	return c.userInfo(id, nick)
}

func (c *TSClient) GetChatInfo(ctx context.Context, portal *bridgev2.Portal) (*bridgev2.ChatInfo, error) {
	return c.chatInfo(portal.ID)
}

func (c *TSClient) GetUserInfo(ctx context.Context, ghost *bridgev2.Ghost) (*bridgev2.UserInfo, error) {
	uid, _ := UIDFromGhost(ghost.ID)
	c.mu.Lock()
	nick := c.nicks[uid]
	c.mu.Unlock()
	if nick == "" && ghost.Name != "" {
		nick = ghost.Name
	}
	return c.userInfo(ghost.ID, nick), nil
}

func (c *TSClient) IsThisUser(ctx context.Context, userID networkid.UserID) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ownUID != "" && userID == GhostID(c.ownUID)
}

// GetCapabilities: nur Text.
func (c *TSClient) GetCapabilities(ctx context.Context, portal *bridgev2.Portal) *event.RoomFeatures {
	return &event.RoomFeatures{
		ID: "de.family-price.teamspeak.capabilities.2026_12_15",
		Formatting: event.FormattingFeatureMap{
			event.FmtBold:       event.CapLevelDropped,
			event.FmtItalic:     event.CapLevelDropped,
			event.FmtInlineCode: event.CapLevelDropped,
			event.FmtCodeBlock:  event.CapLevelDropped,
		},
		File:            event.FileFeatureMap{},
		MaxTextLength:   4000,
		Reply:           event.CapLevelDropped,
		Edit:            event.CapLevelRejected,
		Delete:          event.CapLevelRejected,
		Reaction:        event.CapLevelRejected,
		Thread:          event.CapLevelUnsupported,
		LocationMessage: event.CapLevelRejected,
		Poll:            event.CapLevelRejected,
	}
}

// ErrOnlyText: TeamSpeak-Chat kennt nur Text.
var ErrOnlyText = bridgev2.WrapErrorInStatus(errors.New("TeamSpeak kann nur Text, keine Bilder, Dateien oder Sprachnachrichten.")).
	WithIsCertain(true).WithErrorAsMessage().WithSendNotice(true)

// tsMaxMessage: TeamSpeak nimmt bis 1024 Zeichen je Nachricht; etwas Luft für den Namen.
const tsMaxMessage = 1000

func (c *TSClient) HandleMatrixMessage(ctx context.Context, msg *bridgev2.MatrixMessage) (*bridgev2.MatrixMessageResponse, error) {
	switch msg.Content.MsgType {
	case event.MsgText, event.MsgNotice, event.MsgEmote:
	default:
		return nil, ErrOnlyText
	}
	body := strings.TrimSpace(msg.Content.Body)
	if body == "" {
		return nil, fmt.Errorf("leere Nachricht")
	}
	if c.Main.Config.PrefixName {
		name := c.senderName(ctx, msg)
		if msg.Content.MsgType == event.MsgEmote {
			body = "* " + name + " " + body
		} else {
			body = name + ": " + body
		}
	}
	conn, mode, target, err := c.route(ctx, msg.Portal.ID)
	if err != nil {
		return nil, bridgev2.WrapErrorInStatus(err).WithIsCertain(true).WithErrorAsMessage().WithSendNotice(true)
	}
	for _, part := range SplitMessage(body, tsMaxMessage) {
		if _, err := conn.Run(ctx, "sendtextmessage", "targetmode", mode, "target", target, "msg", TextToBBCode(part)); err != nil {
			return nil, fmt.Errorf("an TeamSpeak senden: %w", err)
		}
	}
	c.mu.Lock()
	own := c.ownUID
	c.mu.Unlock()
	sender := GhostID(own)
	if _, err := c.UserLogin.Bridge.GetGhostByID(ctx, sender); err != nil {
		return nil, fmt.Errorf("Absender anlegen: %w", err)
	}
	return &bridgev2.MatrixMessageResponse{DB: &database.Message{
		ID:        networkid.MessageID("mx-" + string(msg.Event.ID)),
		SenderID:  sender,
		Timestamp: time.UnixMilli(msg.Event.Timestamp),
	}}, nil
}

// route findet Verbindung, targetmode und target für einen Raum.
func (c *TSClient) route(ctx context.Context, id networkid.PortalID) (*tsquery.Conn, string, string, error) {
	kind, cid, ghost := portalKind(id)
	c.mu.Lock()
	main, sid := c.main, c.serverID
	s := c.sessions[cid]
	c.mu.Unlock()
	switch kind {
	case "server":
		if main == nil {
			return nil, "", "", errors.New("Gerade nicht mit TeamSpeak verbunden")
		}
		return main, "3", sid, nil
	case "channel":
		if s == nil {
			return nil, "", "", errors.New("Dieser Kanal wird nicht (mehr) gespiegelt")
		}
		s.mu.Lock()
		conn := s.conn
		s.mu.Unlock()
		if conn == nil {
			return nil, "", "", errors.New("Die Verbindung in diesen Kanal steht gerade nicht")
		}
		return conn, "2", strconv.Itoa(cid), nil
	case "dm":
		if main == nil {
			return nil, "", "", errors.New("Gerade nicht mit TeamSpeak verbunden")
		}
		uid, ok := UIDFromGhost(ghost)
		if !ok {
			return nil, "", "", errors.New("Unbekannter TeamSpeak-Nutzer")
		}
		recs, err := main.Run(ctx, "clientgetids", "cluid", uid)
		if err != nil || len(recs) == 0 || recs[0]["clid"] == "" {
			return nil, "", "", errors.New("Die Person ist gerade nicht auf dem TeamSpeak-Server, private Nachrichten gehen nur an Verbundene")
		}
		return main, "1", recs[0]["clid"], nil
	}
	return nil, "", "", fmt.Errorf("unbekannter Chat %q", id)
}

// senderName: Anzeigename des Matrix-Absenders im Raum, sonst sein Localpart.
func (c *TSClient) senderName(ctx context.Context, msg *bridgev2.MatrixMessage) string {
	if member, err := c.UserLogin.Bridge.Matrix.GetMemberInfo(ctx, msg.Portal.MXID, msg.Event.Sender); err == nil &&
		member != nil && member.Displayname != "" {
		return member.Displayname
	}
	return msg.Event.Sender.Localpart()
}
