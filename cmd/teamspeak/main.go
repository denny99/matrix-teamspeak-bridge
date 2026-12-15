// TeamSpeak: Matrix-Bridge (mautrix bridgev2) für den Text-Chat eines TeamSpeak-Servers über die
// SSH-Query. Ein Raum je Kanal, einer für den Server-Chat, Direktchats für private Nachrichten.
package main

import (
	"maunium.net/go/mautrix/bridgev2/matrix/mxmain"

	"teamspeak/pkg/connector"
)

// Werden beim Bauen mit -X gesetzt.
var (
	Tag       = "unknown"
	Commit    = "unknown"
	BuildTime = "unknown"
)

var m = mxmain.BridgeMain{
	Name:        "teamspeak",
	URL:         "https://family-price.de",
	Description: "Text-Chat eines TeamSpeak-Servers im Matrix-Messenger.",
	Version:     "0.1.0",
	Connector:   &connector.TeamSpeakConnector{},
}

func main() {
	m.InitVersion(Tag, Commit, BuildTime)
	m.Run()
}
