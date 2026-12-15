package connector

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

// UserLoginMetadata liegt in der Tabelle user_login der Bridge-DB. Ein Login über den Login-Weg trägt
// hier seine Zugangsdaten (Address leer = Altlogin "query" aus der Config mit Passwortdatei). Nie loggen.
type UserLoginMetadata struct {
	Address    string `json:"address,omitempty"` // host:port der SSH-Query
	User       string `json:"user,omitempty"`
	Password   string `json:"password,omitempty"`
	ServerPort int    `json:"server_port,omitempty"`
	ServerID   int    `json:"server_id,omitempty"`
	Nickname   string `json:"nickname,omitempty"`
	// HostKeys: je Adresse der beim ersten Verbinden gesehene SSH-Fingerabdruck (wenn network.host_key
	// leer ist). Je Adresse, damit ein Umzug auf einen anderen Server nicht an der Prüfung scheitert.
	HostKeys map[string]string `json:"host_keys,omitempty"`
}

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

// Start: kein stilles Anmelden. Logins entstehen über den Login-Weg (Provisioning oder "login" beim
// Bot); ein schon gespeicherter Altlogin "query" verbindet weiter mit den Werten aus der Config.
func (tc *TeamSpeakConnector) Start(ctx context.Context) error {
	return nil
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
