package connector

import (
	"encoding/base64"
	"encoding/hex"
	"strconv"
	"strings"

	"maunium.net/go/mautrix/bridgev2/networkid"
)

// Ghost-IDs: Matrix-Localparts erlauben nur a-z 0-9 . _ = - /. Eine TeamSpeak-UID ist Base64 von
// 20 Bytes ("q7Zb…+/=") und wird deshalb hex: @teamspeak_<40 hex>. Alles andere (z. B. "serveradmin")
// bekommt "x" + hex der Zeichen. Beides lässt sich zurückrechnen (UIDFromGhost).

// GhostID macht aus einer TeamSpeak-UID die Ghost-ID.
func GhostID(uid string) networkid.UserID {
	if b, err := base64.StdEncoding.DecodeString(uid); err == nil && len(b) > 0 &&
		base64.StdEncoding.EncodeToString(b) == uid {
		return networkid.UserID(hex.EncodeToString(b))
	}
	return networkid.UserID("x" + hex.EncodeToString([]byte(uid)))
}

// UIDFromGhost rechnet GhostID zurück. ok=false, wenn die ID nicht von GhostID stammt.
func UIDFromGhost(id networkid.UserID) (string, bool) {
	s := string(id)
	if strings.HasPrefix(s, "x") {
		b, err := hex.DecodeString(s[1:])
		if err != nil {
			return "", false
		}
		return string(b), true
	}
	b, err := hex.DecodeString(s)
	if err != nil || len(b) == 0 {
		return "", false
	}
	return base64.StdEncoding.EncodeToString(b), true
}

// Portal-IDs: ein Raum je Kanal, einer für den Server-Chat, ein Direktchat je TS-Nutzer.
const (
	portalServer   = "server"
	portalChanPref = "channel:"
	portalDMPref   = "dm:"
)

func channelPortalID(cid int) networkid.PortalID {
	return networkid.PortalID(portalChanPref + strconv.Itoa(cid))
}

func dmPortalID(ghost networkid.UserID) networkid.PortalID {
	return networkid.PortalID(portalDMPref + string(ghost))
}

// portalKind zerlegt eine Portal-ID: kind ist "server", "channel" oder "dm".
func portalKind(id networkid.PortalID) (kind string, cid int, ghost networkid.UserID) {
	s := string(id)
	switch {
	case s == portalServer:
		return "server", 0, ""
	case strings.HasPrefix(s, portalChanPref):
		n, err := strconv.Atoi(strings.TrimPrefix(s, portalChanPref))
		if err != nil {
			return "", 0, ""
		}
		return "channel", n, ""
	case strings.HasPrefix(s, portalDMPref):
		return "dm", 0, networkid.UserID(strings.TrimPrefix(s, portalDMPref))
	}
	return "", 0, ""
}
