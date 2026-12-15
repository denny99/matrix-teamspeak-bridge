package connector

import (
	"strings"
	"testing"
	"unicode/utf8"

	"maunium.net/go/mautrix/bridgev2/networkid"
)

func TestGhostIDRoundTrip(t *testing.T) {
	for _, uid := range []string{
		"q7ZbXwJQ+2aZ3c/F0vfEgHnwzOI=", // typische TS-UID (Base64 von 20 Bytes)
		"serveradmin",
		"ServerQuery",
		"abc=", // gültiges Base64, aber nicht kanonisch? (3 Zeichen → wird kanonisch geprüft)
		"a b|c",
	} {
		id := GhostID(uid)
		for _, r := range string(id) {
			if !(r >= 'a' && r <= 'f' || r >= '0' && r <= '9' || r == 'x') {
				t.Errorf("GhostID(%q) = %q enthält %q", uid, id, r)
			}
		}
		back, ok := UIDFromGhost(id)
		if !ok || back != uid {
			t.Errorf("UIDFromGhost(GhostID(%q)) = %q, %v", uid, back, ok)
		}
	}
	if got := GhostID("q7ZbXwJQ+2aZ3c/F0vfEgHnwzOI="); len(got) != 40 {
		t.Errorf("TS-UID soll 40 hex ergeben, ist %q", got)
	}
}

func TestPortalKind(t *testing.T) {
	if k, cid, _ := portalKind(channelPortalID(42)); k != "channel" || cid != 42 {
		t.Errorf("channel: %s %d", k, cid)
	}
	if k, _, g := portalKind(dmPortalID("ab12")); k != "dm" || g != networkid.UserID("ab12") {
		t.Errorf("dm: %s %s", k, g)
	}
	if k, _, _ := portalKind(portalServer); k != "server" {
		t.Errorf("server: %s", k)
	}
	if k, _, _ := portalKind("channel:x"); k != "" {
		t.Errorf("kaputte ID erkannt: %s", k)
	}
}

func TestBBCodeToText(t *testing.T) {
	cases := map[string]string{
		"[URL]https://x.de/a[/URL] schau":                 "https://x.de/a schau",
		"[url=https://x.de]hier[/url]":                    "hier (https://x.de)",
		"[URL=https://x.de]https://x.de[/URL]":            "https://x.de",
		"[b]fett[/b] [COLOR=#ff0000]rot[/COLOR] [i]k[/i]": "fett rot k",
		"[spacer] bleibt, [foo] auch":                     "[spacer] bleibt, [foo] auch",
	}
	for in, want := range cases {
		if got := BBCodeToText(in); got != want {
			t.Errorf("BBCodeToText(%q) = %q, will %q", in, got, want)
		}
	}
}

func TestTextToBBCode(t *testing.T) {
	got := TextToBBCode("Guck: https://example.org/x?y=1. Und http://a.b")
	want := "Guck: [URL]https://example.org/x?y=1[/URL]. Und [URL]http://a.b[/URL]"
	if got != want {
		t.Fatalf("got %q", got)
	}
	if got := TextToBBCode("ohne Link"); got != "ohne Link" {
		t.Fatalf("got %q", got)
	}
}

func TestSplitMessage(t *testing.T) {
	if parts := SplitMessage("kurz", 10); len(parts) != 1 || parts[0] != "kurz" {
		t.Fatalf("kurz: %v", parts)
	}
	long := strings.Repeat("wort ", 500) // 2500 Zeichen
	parts := SplitMessage(long, 1000)
	if len(parts) != 3 {
		t.Fatalf("len = %d", len(parts))
	}
	for _, p := range parts {
		if utf8.RuneCountInString(p) > 1000 || strings.HasPrefix(p, " ") || strings.HasSuffix(p, " ") {
			t.Errorf("Teil falsch: %d Zeichen", utf8.RuneCountInString(p))
		}
	}
	// Ohne Leerzeichen hart schneiden, Mehrbyte-Zeichen nicht zerreißen.
	parts = SplitMessage(strings.Repeat("ä", 25), 10)
	if len(parts) != 3 || parts[2] != strings.Repeat("ä", 5) {
		t.Fatalf("hart: %v", parts)
	}
	if SplitMessage("   ", 10) != nil {
		t.Fatal("leer soll nil sein")
	}
}

func TestWantsChannel(t *testing.T) {
	all := &Config{}
	if !all.wantsChannel("1", "Lobby") || all.wantsChannel("2", "[cspacer]---") {
		t.Error("alle Kanäle ohne Spacer")
	}
	some := &Config{Channels: []string{"Gaming", "7"}}
	if !some.wantsChannel("3", "gaming") || !some.wantsChannel("7", "X") || some.wantsChannel("8", "Lobby") {
		t.Error("Auswahl nach Name/ID")
	}
	if spacerTitle("[cspacer0]Gaming") != "Gaming" {
		t.Error("spacerTitle")
	}
}

func TestConfigDefaults(t *testing.T) {
	c := &Config{Address: "ts.example.org"}
	c.applyDefaults()
	if c.Address != "ts.example.org:10022" || c.ServerPort != 9987 || c.Nickname == "" || c.CommandGapMS != 350 {
		t.Fatalf("%+v", c)
	}
	if err := c.ready(); err == nil {
		t.Fatal("ohne user/password soll ready scheitern")
	}
}
