package tsquery

import (
	"bufio"
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestEscapeRoundTrip(t *testing.T) {
	cases := map[string]string{
		"hallo welt":         `hallo\swelt`,
		`a|b`:                `a\pb`,
		`http://x.de/a b`:    `http:\/\/x.de\/a\sb`,
		`C:\pfad`:            `C:\\pfad`,
		"zeile1\nzeile2\tx": `zeile1\nzeile2\tx`,
		"äöü ß 😀":           `äöü\sß\s😀`,
		"":                   "",
	}
	for in, want := range cases {
		if got := Escape(in); got != want {
			t.Errorf("Escape(%q) = %q, will %q", in, got, want)
		}
		if back := Unescape(Escape(in)); back != in {
			t.Errorf("Unescape(Escape(%q)) = %q", in, back)
		}
	}
}

func TestUnescapeUnknownSequence(t *testing.T) {
	if got := Unescape(`a\qb\`); got != `a\qb\` {
		t.Fatalf("got %q", got)
	}
}

func TestParseRecords(t *testing.T) {
	recs := ParseRecords(`cid=1 pid=0 channel_name=Default\sChannel channel_topic|cid=2 pid=0 channel_name=AFK\p\/x`)
	if len(recs) != 2 {
		t.Fatalf("len = %d", len(recs))
	}
	if recs[0]["channel_name"] != "Default Channel" || recs[0]["cid"] != "1" {
		t.Errorf("rec0 = %v", recs[0])
	}
	if v, ok := recs[0]["channel_topic"]; !ok || v != "" {
		t.Errorf("leerer Schlüssel fehlt: %v", recs[0])
	}
	if recs[1]["channel_name"] != "AFK|/x" {
		t.Errorf("rec1 = %v", recs[1])
	}
}

func TestCommand(t *testing.T) {
	got := Command("sendtextmessage", "targetmode", "2", "target", "0", "msg", "Hi | du / da")
	want := `sendtextmessage targetmode=2 target=0 msg=Hi\s\p\sdu\s\/\sda`
	if got != want {
		t.Fatalf("got %q", got)
	}
	if got := Command("channellist", "-topic", Flag); got != "channellist -topic" {
		t.Fatalf("flag: %q", got)
	}
}

// fakeServer spielt eine TS-Query über eine Pipe: Begrüßung mit "\n\r" wie TS3, Antworten aus answers,
// und schickt bei "whoami" vorher ein Ereignis dazwischen.
func fakeServer(t *testing.T, srv net.Conn, answers map[string][]string) {
	t.Helper()
	go func() {
		w := bufio.NewWriter(srv)
		w.WriteString("TS3\n\rWelcome to the TeamSpeak 3 ServerQuery interface, type \"help\" for a list of commands.\n\r")
		w.Flush()
		sc := bufio.NewScanner(srv)
		for sc.Scan() {
			cmd := sc.Text()
			name, _, _ := strings.Cut(cmd, " ")
			if name == "whoami" {
				w.WriteString("notifytextmessage targetmode=3 msg=Servernachricht\\smit\\p invokerid=7 invokername=Max invokeruid=abc=\n\r")
			}
			if lines, ok := answers[name]; ok {
				for _, l := range lines {
					w.WriteString(l + "\n\r")
				}
			} else {
				w.WriteString("error id=256 msg=command\\snot\\sfound\n\r")
			}
			w.Flush()
		}
	}()
}

func TestConnExecAndNotify(t *testing.T) {
	cli, srv := net.Pipe()
	notes := make(chan Notification, 4)
	fakeServer(t, srv, map[string][]string{
		"whoami":      {"virtualserver_status=online client_id=3 client_channel_id=1 client_unique_identifier=xyz=", "error id=0 msg=ok"},
		"channellist": {"cid=1 channel_name=A|cid=2 channel_name=B\\sC", "error id=0 msg=ok"},
		"use":         {"error id=0 msg=ok"},
	})
	c := NewConn(cli, &Limiter{Gap: time.Millisecond}, func(n Notification) { notes <- n })
	defer c.Close()
	ctx := context.Background()

	if _, err := c.Run(ctx, "use", "port", "9987"); err != nil {
		t.Fatal(err)
	}
	recs, err := c.Run(ctx, "whoami")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0]["client_id"] != "3" || recs[0]["client_unique_identifier"] != "xyz=" {
		t.Fatalf("whoami = %v", recs)
	}
	select {
	case n := <-notes:
		if n.Name != "notifytextmessage" || n.Data["msg"] != "Servernachricht mit|" || n.Data["invokerid"] != "7" {
			t.Fatalf("notify = %+v", n)
		}
	case <-time.After(time.Second):
		t.Fatal("kein Ereignis")
	}
	recs, err = c.Run(ctx, "channellist")
	if err != nil || len(recs) != 2 || recs[1]["channel_name"] != "B C" {
		t.Fatalf("channellist = %v, %v", recs, err)
	}
	_, err = c.Run(ctx, "gibtsnicht")
	if !IsCode(err, 256) {
		t.Fatalf("err = %v", err)
	}
}

func TestConnClosedByServer(t *testing.T) {
	cli, srv := net.Pipe()
	c := NewConn(cli, nil, nil)
	srv.Close()
	select {
	case <-c.Done():
	case <-time.After(time.Second):
		t.Fatal("Done nicht zu")
	}
	if c.Err() != io.EOF && c.Err() == nil {
		t.Fatalf("err = %v", c.Err())
	}
	if _, err := c.Run(context.Background(), "whoami"); err == nil {
		t.Fatal("Befehl auf toter Verbindung ohne Fehler")
	}
}

func TestExecRejectsNewline(t *testing.T) {
	cli, _ := net.Pipe()
	c := NewConn(cli, nil, nil)
	defer c.Close()
	if _, err := c.Exec(context.Background(), "a\nb"); err == nil {
		t.Fatal("Zeilenumbruch nicht abgelehnt")
	}
}

func TestRunRetriesOnFlood(t *testing.T) {
	cli, srv := net.Pipe()
	go func() {
		w := bufio.NewWriter(srv)
		sc := bufio.NewScanner(srv)
		n := 0
		for sc.Scan() {
			n++
			if n == 1 {
				w.WriteString("error id=524 msg=client\\sis\\sflooding\\s(please\\swait\\s1\\sseconds)\n")
			} else {
				w.WriteString("client_id=9\nerror id=0 msg=ok\n")
			}
			w.Flush()
		}
	}()
	c := NewConn(cli, nil, nil)
	defer c.Close()
	start := time.Now()
	recs, err := c.Run(context.Background(), "whoami")
	if err != nil || len(recs) != 1 || recs[0]["client_id"] != "9" {
		t.Fatalf("recs=%v err=%v", recs, err)
	}
	if d := time.Since(start); d < time.Second {
		t.Fatalf("nicht gewartet: %s", d)
	}
}
