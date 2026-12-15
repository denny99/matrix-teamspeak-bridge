//go:build integration

// Gegen einen echten TeamSpeak-Server mit SSH-Query, z. B. lokal:
//
//	docker run -d --name ts6-test -p 127.0.0.1:10022:10022 -e TSSERVER_LICENSE_ACCEPTED=accept \
//	  -e TSSERVER_QUERY_SSH_ENABLED=1 -e TSSERVER_QUERY_ADMIN_PASSWORD=… teamspeaksystems/teamspeak6-server
//	TS_ADDR=127.0.0.1:10022 TS_USER=serveradmin TS_PASSWORD_FILE=… go test -tags integration ./pkg/tsquery/
package tsquery

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func dialTest(t *testing.T, notify func(Notification)) *Conn {
	t.Helper()
	pw, err := os.ReadFile(os.Getenv("TS_PASSWORD_FILE"))
	if err != nil {
		t.Skip("TS_PASSWORD_FILE fehlt")
	}
	c, err := DialSSH(context.Background(), SSHOptions{
		Addr:     os.Getenv("TS_ADDR"),
		User:     os.Getenv("TS_USER"),
		Password: strings.TrimSpace(string(pw)),
	}, &Limiter{Gap: 50 * time.Millisecond}, notify)
	if err != nil {
		t.Fatalf("DialSSH: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func must(t *testing.T, c *Conn, name string, args ...string) []Record {
	t.Helper()
	recs, err := c.Run(context.Background(), name, args...)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return recs
}

func waitText(t *testing.T, ch <-chan Notification, mode string) Record {
	t.Helper()
	for {
		select {
		case n := <-ch:
			if n.Name == "notifytextmessage" && n.Data["targetmode"] == mode {
				return n.Data
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("keine Nachricht mit targetmode=%s", mode)
		}
	}
}

func TestIntegrationChannelServerPrivate(t *testing.T) {
	ctx := context.Background()
	recv := make(chan Notification, 32)
	a := dialTest(t, func(n Notification) { recv <- n })
	b := dialTest(t, nil)
	for _, c := range []*Conn{a, b} {
		must(t, c, "use", "port", "9987")
	}
	must(t, a, "clientupdate", "client_nickname", "Matrix Test A")
	must(t, b, "clientupdate", "client_nickname", "Matrix | Test/B")
	// Nickname doppelt → 513
	if _, err := b.Run(ctx, "clientupdate", "client_nickname", "Matrix Test A"); !IsCode(err, ErrNicknameInUse) {
		t.Errorf("doppelter Nickname: %v", err)
	}

	chans := must(t, a, "channelcreate", "channel_name", "Brücke Test "+time.Now().Format("150405"), "channel_topic", "Thema mit | und /")
	cid := chans[0]["cid"]
	t.Cleanup(func() { _, _ = b.Run(ctx, "channeldelete", "cid", cid, "force", "1") })

	whoA := must(t, a, "whoami")[0]
	whoB := must(t, b, "whoami")[0]
	if whoA["client_unique_identifier"] == "" || whoA["virtualserver_id"] == "" {
		t.Fatalf("whoami: %v", whoA)
	}
	for _, x := range []struct {
		c   *Conn
		who Record
	}{{a, whoA}, {b, whoB}} {
		if _, err := x.c.Run(ctx, "clientmove", "clid", x.who["client_id"], "cid", cid); err != nil && !IsCode(err, ErrAlreadyMember) {
			t.Fatalf("clientmove: %v", err)
		}
	}
	must(t, a, "servernotifyregister", "event", "textchannel", "id", cid)
	must(t, a, "servernotifyregister", "event", "textserver")
	must(t, a, "servernotifyregister", "event", "textprivate")

	list := must(t, a, "channellist", "-topic", Flag)
	found := false
	for _, r := range list {
		if r["cid"] == cid {
			found = r["channel_topic"] == "Thema mit | und /"
		}
	}
	if !found {
		t.Errorf("Kanal mit Thema nicht in channellist: %v", list)
	}

	msg := `Hallo | Welt / C:\pfad ä 😀 [URL]https://x.de[/URL]`
	must(t, b, "sendtextmessage", "targetmode", "2", "target", cid, "msg", msg)
	got := waitText(t, recv, "2")
	if got["msg"] != msg || got["invokername"] != "Matrix | Test/B" || got["invokeruid"] == "" {
		t.Errorf("Kanal: %v", got)
	}

	must(t, b, "sendtextmessage", "targetmode", "3", "target", whoB["virtualserver_id"], "msg", "an alle")
	if got := waitText(t, recv, "3"); got["msg"] != "an alle" {
		t.Errorf("Server: %v", got)
	}

	ids := must(t, b, "clientgetids", "cluid", whoA["client_unique_identifier"])
	if len(ids) == 0 || ids[0]["clid"] == "" {
		t.Fatalf("clientgetids: %v", ids)
	}
	must(t, b, "sendtextmessage", "targetmode", "1", "target", whoA["client_id"], "msg", "privat\nzweite Zeile")
	if got := waitText(t, recv, "1"); got["msg"] != "privat\nzweite Zeile" {
		t.Errorf("Privat: %v", got)
	}
	t.Logf("TS6 ok: whoami=%v", whoA)
}
