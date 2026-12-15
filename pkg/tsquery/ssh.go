package tsquery

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// SSHOptions: Zugang zur SSH-Query (TS3 ab 3.3, TS6). Angemeldet wird über SSH selbst, ein
// "login"-Befehl ist nicht nötig.
type SSHOptions struct {
	Addr     string // host:port, z. B. ts.example.org:10022
	User     string
	Password string
	// HostKey: erwarteter Fingerabdruck "SHA256:…" (wie ssh-keygen -l). Leer = jeden annehmen und
	// den gesehenen über OnHostKey melden (Trust on first use macht der Aufrufer).
	HostKey   string
	OnHostKey func(fingerprint string)
	Timeout   time.Duration
}

// ErrHostKeyMismatch: der Server zeigt einen anderen Schlüssel als erwartet.
var ErrHostKeyMismatch = errors.New("SSH-Schlüssel des TeamSpeak-Servers hat sich geändert")

// Fingerprint wie ssh-keygen -l: "SHA256:" + Base64 ohne Auffüllung.
func Fingerprint(key ssh.PublicKey) string {
	sum := sha256.Sum256(key.Marshal())
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

type sshStream struct {
	client  *ssh.Client
	session *ssh.Session
	in      io.WriteCloser
	out     io.Reader
}

func (s *sshStream) Read(p []byte) (int, error)  { return s.out.Read(p) }
func (s *sshStream) Write(p []byte) (int, error) { return s.in.Write(p) }
func (s *sshStream) Close() error {
	_ = s.session.Close()
	return s.client.Close()
}

// DialSSH öffnet die SSH-Query und startet die Shell (ohne PTY, damit nichts zurückgespiegelt wird).
func DialSSH(ctx context.Context, opt SSHOptions, limiter *Limiter, notify func(Notification)) (*Conn, error) {
	timeout := opt.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	cfg := &ssh.ClientConfig{
		User: opt.User,
		Auth: []ssh.AuthMethod{
			ssh.Password(opt.Password),
			ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range answers {
					answers[i] = opt.Password
				}
				return answers, nil
			}),
		},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			fp := Fingerprint(key)
			if opt.HostKey != "" && !strings.EqualFold(strings.TrimSpace(opt.HostKey), fp) {
				return fmt.Errorf("%w: erwartet %s, bekommen %s", ErrHostKeyMismatch, opt.HostKey, fp)
			}
			if opt.OnHostKey != nil {
				opt.OnHostKey(fp)
			}
			return nil
		},
		Timeout: timeout,
	}
	d := net.Dialer{Timeout: timeout}
	raw, err := d.DialContext(ctx, "tcp", opt.Addr)
	if err != nil {
		return nil, err
	}
	_ = raw.SetDeadline(time.Now().Add(timeout))
	sc, chans, reqs, err := ssh.NewClientConn(raw, opt.Addr, cfg)
	if err != nil {
		_ = raw.Close()
		return nil, err
	}
	_ = raw.SetDeadline(time.Time{})
	client := ssh.NewClient(sc, chans, reqs)
	sess, err := client.NewSession()
	if err != nil {
		_ = client.Close()
		return nil, err
	}
	in, err := sess.StdinPipe()
	if err != nil {
		_ = client.Close()
		return nil, err
	}
	out, err := sess.StdoutPipe()
	if err != nil {
		_ = client.Close()
		return nil, err
	}
	if err := sess.Shell(); err != nil {
		_ = client.Close()
		return nil, err
	}
	return NewConn(&sshStream{client: client, session: sess, in: in, out: out}, limiter, notify), nil
}
