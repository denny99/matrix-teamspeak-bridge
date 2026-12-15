package connector

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/event"
)

// Join-Link im Raum: Die App zeigt in TeamSpeak-Räumen einen Knopf, der den echten TeamSpeak-Client
// direkt in den Kanal bringt (ts3server://…, versteht TS3 und TS6). Die Bridge legt ihn als Raum-State
// ab. Kein Server-Passwort im Link: das kennt der Client selbst oder fragt danach.

// JoinStateType ist der Typ des Raum-States (state_key "").
var JoinStateType = event.Type{Type: "com.deltastone.teamspeak.channel", Class: event.StateEventType}

// JoinInfo ist der Inhalt des Raum-States.
type JoinInfo struct {
	URL         string `json:"url"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	ChannelID   int    `json:"channel_id,omitempty"`
	ChannelPath string `json:"channel_path,omitempty"`
	ServerName  string `json:"server_name,omitempty"`
}

// PortalMetadata merkt sich den zuletzt gesetzten Link, damit er nur bei Änderung neu geschrieben wird.
type PortalMetadata struct {
	JoinURL string `json:"join_url,omitempty"`
}

// JoinURL baut ts3server://host?port=…&channel=A/B&cid=…; channelPath leer = nur der Server.
// Die Teile des Kanalpfads werden einzeln kodiert, "/" bleibt Trenner.
func JoinURL(host string, port int, channelPath string, cid int) string {
	var b strings.Builder
	b.WriteString("ts3server://")
	if strings.Contains(host, ":") { // IPv6
		b.WriteString("[" + host + "]")
	} else {
		b.WriteString(host)
	}
	b.WriteString("?port=" + strconv.Itoa(port))
	if channelPath != "" {
		parts := strings.Split(channelPath, "/")
		for i, p := range parts {
			parts[i] = strings.ReplaceAll(url.QueryEscape(p), "+", "%20")
		}
		b.WriteString("&channel=" + strings.Join(parts, "%2F"))
	}
	if cid > 0 {
		b.WriteString("&cid=" + strconv.Itoa(cid))
	}
	return b.String()
}

// channelPathLocked: Namen vom obersten Kanal bis zu cid, mit "/" getrennt. Aufrufer hält c.mu.
// Ein "/" im Namen selbst wird zu "∕", sonst wäre der Pfad mehrdeutig.
func (c *TSClient) channelPathLocked(cid int) string {
	var names []string
	seen := map[int]bool{}
	for id := cid; id > 0 && !seen[id]; {
		seen[id] = true
		ch, ok := c.channels[id]
		if !ok {
			break
		}
		names = append([]string{strings.ReplaceAll(ch.Name, "/", "∕")}, names...)
		id = ch.Parent
	}
	return strings.Join(names, "/")
}

// voiceHost: beim Altlogin network.voice_host, sonst der Host der Query-Adresse.
func (c *TSClient) voiceHost(a access) string {
	if c.fromConfig() && c.Main.Config.VoiceHost != "" {
		return c.Main.Config.VoiceHost
	}
	return a.host()
}

// joinInfo für einen Raum; nil, wenn es für ihn keinen Link gibt (Direktchats).
func (c *TSClient) joinInfo(id networkid.PortalID) *JoinInfo {
	kind, cid, _ := portalKind(id)
	a, err := c.access()
	if err != nil {
		return nil
	}
	host := c.voiceHost(a)
	c.mu.Lock()
	defer c.mu.Unlock()
	port := c.voicePort
	if port == 0 {
		port = a.voicePort()
	}
	info := &JoinInfo{Host: host, Port: port, ServerName: c.serverName}
	switch kind {
	case "server":
	case "channel":
		if _, ok := c.channels[cid]; !ok {
			return nil
		}
		info.ChannelID = cid
		info.ChannelPath = c.channelPathLocked(cid)
	default:
		return nil
	}
	if info.Host == "" {
		return nil
	}
	info.URL = JoinURL(info.Host, info.Port, info.ChannelPath, info.ChannelID)
	return info
}

// queueJoinLink setzt den Link im Raum, sobald es ihn gibt. Läuft als eigenes Ereignis hinter dem
// Resync her, weil beim Anlegen eines Raums ExtraUpdates noch vor der Raum-ID kommt.
func (c *TSClient) queueJoinLink(id networkid.PortalID) {
	info := c.joinInfo(id)
	if info == nil {
		return
	}
	c.UserLogin.QueueRemoteEvent(&simplevent.ChatInfoChange{
		EventMeta: simplevent.EventMeta{
			Type:      bridgev2.RemoteEventChatInfoChange,
			PortalKey: c.portalKey(id),
			Timestamp: time.Now(),
		},
		ChatInfoChange: &bridgev2.ChatInfoChange{ChatInfo: &bridgev2.ChatInfo{
			ExtraUpdates: func(ctx context.Context, portal *bridgev2.Portal) bool {
				return c.applyJoinLink(ctx, portal, info)
			},
		}},
	})
}

func (c *TSClient) applyJoinLink(ctx context.Context, portal *bridgev2.Portal, info *JoinInfo) bool {
	if portal.MXID == "" {
		return false
	}
	meta, ok := portal.Metadata.(*PortalMetadata)
	if !ok || meta == nil {
		meta = &PortalMetadata{}
		portal.Metadata = meta
	}
	if meta.JoinURL == info.URL {
		return false
	}
	content := &event.Content{Raw: map[string]any{
		"url":          info.URL,
		"host":         info.Host,
		"port":         info.Port,
		"channel_id":   info.ChannelID,
		"channel_path": info.ChannelPath,
		"server_name":  info.ServerName,
	}}
	if _, err := c.UserLogin.Bridge.Bot.SendState(ctx, portal.MXID, JoinStateType, "", content, time.Now()); err != nil {
		c.log.Warn().Err(err).Str("room_id", string(portal.MXID)).Msg("Join-Link nicht gesetzt")
		return false
	}
	meta.JoinURL = info.URL
	return true
}
