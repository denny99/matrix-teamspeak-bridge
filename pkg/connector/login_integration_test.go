//go:build integration

package connector

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"teamspeak/pkg/tsquery"
)

// go test -tags 'goolm integration' ./pkg/connector/ -run Probe  (TS_ADDR, TS_USER, TS_PASSWORD_FILE wie in tsquery)
func TestProbeAgainstServer(t *testing.T) {
	addr, user, pwFile := os.Getenv("TS_ADDR"), os.Getenv("TS_USER"), os.Getenv("TS_PASSWORD_FILE")
	if addr == "" || user == "" || pwFile == "" {
		t.Skip("TS_ADDR, TS_USER, TS_PASSWORD_FILE setzen")
	}
	b, err := os.ReadFile(pwFile)
	if err != nil {
		t.Fatal(err)
	}
	pw := strings.TrimSpace(string(b))
	lim := &tsquery.Limiter{Gap: 350 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	ok := access{Address: addr, User: user, Password: pw, ServerPort: 9987}
	res, err := probe(ctx, ok, lim)
	if err != nil || res.fingerprint == "" {
		t.Fatalf("Probe: %+v %v (%v)", res, friendlyLoginError(ok, err), err)
	}
	t.Logf("Server %q, Schlüssel %s", res.serverName, res.fingerprint)

	noServer := ok
	noServer.ServerPort = 1234
	if _, err := probe(ctx, noServer, lim); err == nil || !strings.Contains(friendlyLoginError(noServer, err).Error(), "gibt es dort nicht") {
		t.Fatalf("falscher Sprach-Port: %v → %v", err, friendlyLoginError(noServer, err))
	}
	bad := ok
	bad.Password = pw + "x"
	if _, err := probe(ctx, bad, lim); err == nil || !strings.Contains(friendlyLoginError(bad, err).Error(), "Passwort falsch") {
		t.Fatalf("falsches Passwort: %v → %v", err, friendlyLoginError(bad, err))
	}
	// Danach sperrt TS6 die Absender-IP für ein paar Minuten (reason 11, "you may retry in N seconds").
}
