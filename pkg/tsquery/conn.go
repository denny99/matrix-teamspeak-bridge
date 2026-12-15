package tsquery

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Error ist eine Fehlerantwort des Servers ("error id=... msg=...").
type Error struct {
	ID      int
	Message string
	Extra   string
}

func (e *Error) Error() string {
	if e.Extra != "" {
		return fmt.Sprintf("ServerQuery-Fehler %d: %s (%s)", e.ID, e.Message, e.Extra)
	}
	return fmt.Sprintf("ServerQuery-Fehler %d: %s", e.ID, e.Message)
}

// Bekannte Fehlernummern.
const (
	ErrNicknameInUse  = 513
	ErrFlood          = 524
	ErrInvalidClient  = 512
	ErrAlreadyMember  = 770
	ErrPermissions    = 2568
	ErrChannelInvalid = 768
)

// IsCode prüft, ob err eine ServerQuery-Fehlerantwort mit dieser Nummer ist.
func IsCode(err error, id int) bool {
	var e *Error
	return errors.As(err, &e) && e.ID == id
}

// Notification ist ein Ereignis, z. B. "notifytextmessage targetmode=2 msg=... invokerid=5 ...".
type Notification struct {
	Name string
	Data Record
}

// ErrClosed: die Verbindung ist zu.
var ErrClosed = errors.New("ServerQuery-Verbindung geschlossen")

// Limiter begrenzt die Befehle aller Verbindungen zusammen: TeamSpeak sperrt eine IP, die zu viele
// Befehle schickt (Vorgabe 10 in 3 s), außer sie steht auf der Whitelist.
type Limiter struct {
	mu   sync.Mutex
	next time.Time
	Gap  time.Duration
}

// Wait wartet, bis der nächste Befehl erlaubt ist.
func (l *Limiter) Wait(ctx context.Context) error {
	if l == nil || l.Gap <= 0 {
		return nil
	}
	l.mu.Lock()
	now := time.Now()
	at := l.next
	if at.Before(now) {
		at = now
	}
	l.next = at.Add(l.Gap)
	l.mu.Unlock()
	if d := time.Until(at); d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
	return nil
}

// Conn ist eine ServerQuery-Sitzung über einen beliebigen Datenstrom (SSH-Kanal oder im Test eine Pipe).
// Befehle laufen nacheinander; Ereignisse gehen an Notify (aus der Lese-Goroutine, also nicht blockieren).
type Conn struct {
	rw      io.ReadWriteCloser
	limiter *Limiter
	// Notify bekommt jedes Ereignis. Muss vor Start gesetzt sein.
	Notify func(Notification)
	// Timeout je Befehl (Vorgabe 15 s).
	Timeout time.Duration

	cmdMu   sync.Mutex // ein Befehl zur Zeit
	replies chan reply
	done    chan struct{}
	errMu   sync.Mutex
	err     error
	once    sync.Once
}

type reply struct {
	lines []string
	err   error
}

// NewConn startet das Lesen. Die Begrüßung des Servers ("TS3", "Welcome ...") wird übersprungen.
func NewConn(rw io.ReadWriteCloser, limiter *Limiter, notify func(Notification)) *Conn {
	c := &Conn{
		rw:      rw,
		limiter: limiter,
		Notify:  notify,
		Timeout: 15 * time.Second,
		replies: make(chan reply, 1),
		done:    make(chan struct{}),
	}
	go c.readLoop()
	return c
}

// Done ist zu, sobald die Verbindung endet; Err sagt dann warum.
func (c *Conn) Done() <-chan struct{} { return c.done }

func (c *Conn) Err() error {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	return c.err
}

func (c *Conn) Close() error {
	c.fail(ErrClosed)
	return nil
}

func (c *Conn) fail(err error) {
	c.once.Do(func() {
		c.errMu.Lock()
		c.err = err
		c.errMu.Unlock()
		_ = c.rw.Close()
		close(c.done)
	})
}

// splitLines trennt an \n und \r (TS3 schickt "\n\r", TS6 "\n" oder "\r\n").
func splitLines(data []byte, atEOF bool) (advance int, token []byte, err error) {
	for i, b := range data {
		if b == '\n' || b == '\r' {
			return i + 1, data[:i], nil
		}
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func (c *Conn) readLoop() {
	sc := bufio.NewScanner(c.rw)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	sc.Split(splitLines)
	var pending []string
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "notify"):
			name, rest, _ := strings.Cut(line, " ")
			if c.Notify != nil {
				c.Notify(Notification{Name: name, Data: ParseRecord(rest)})
			}
		case strings.HasPrefix(line, "error "):
			rec := ParseRecord(strings.TrimPrefix(line, "error "))
			id, _ := strconv.Atoi(rec["id"])
			var err error
			if id != 0 {
				err = &Error{ID: id, Message: rec["msg"], Extra: rec["extra_msg"]}
			}
			select {
			case c.replies <- reply{lines: pending, err: err}:
			default: // Antwort ohne Befehl (z. B. nach Timeout) verwerfen
			}
			pending = nil
		case line == "TS3" || line == "TS6" || strings.HasPrefix(line, "Welcome to the TeamSpeak") ||
			strings.HasPrefix(line, "Welcome to TeamSpeak"):
			// Begrüßung
		default:
			pending = append(pending, line)
		}
	}
	err := sc.Err()
	if err == nil {
		err = io.EOF
	}
	c.fail(err)
}

// Exec schickt einen fertigen Befehl (siehe Command) und liefert die Datensätze der Antwort.
func (c *Conn) Exec(ctx context.Context, cmd string) ([]Record, error) {
	if strings.ContainsAny(cmd, "\r\n") {
		return nil, fmt.Errorf("Befehl enthält einen Zeilenumbruch")
	}
	c.cmdMu.Lock()
	defer c.cmdMu.Unlock()
	if err := c.limiter.Wait(ctx); err != nil {
		return nil, err
	}
	select {
	case <-c.done:
		return nil, c.Err()
	default:
	}
	// Reste eines abgelaufenen Befehls verwerfen.
	select {
	case <-c.replies:
	default:
	}
	if _, err := io.WriteString(c.rw, cmd+"\n"); err != nil {
		c.fail(err)
		return nil, err
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case r := <-c.replies:
		if r.err != nil {
			return nil, r.err
		}
		var recs []Record
		for _, l := range r.lines {
			recs = append(recs, ParseRecords(l)...)
		}
		return recs, nil
	case <-c.done:
		return nil, c.Err()
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-t.C:
		// Ohne Antwort ist der Zustand der Sitzung unklar: lieber neu verbinden.
		c.fail(fmt.Errorf("keine Antwort auf %q nach %s", commandName(cmd), timeout))
		return nil, c.Err()
	}
}

// Run ist Exec mit Command(name, args...). Meldet der Server Flooding (524), wartet Run die genannte
// Zeit (sonst 2 s) und versucht es bis zu dreimal neu.
func (c *Conn) Run(ctx context.Context, name string, args ...string) ([]Record, error) {
	cmd := Command(name, args...)
	for attempt := 0; ; attempt++ {
		recs, err := c.Exec(ctx, cmd)
		if !IsCode(err, ErrFlood) || attempt >= 3 {
			return recs, err
		}
		t := time.NewTimer(floodWait(err))
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-c.done:
			t.Stop()
			return nil, c.Err()
		case <-t.C:
		}
	}
}

var reWaitSeconds = regexp.MustCompile(`wait (\d+) second`)

// floodWait liest "please wait N seconds" aus der Fehlermeldung (plus 0,5 s Luft).
func floodWait(err error) time.Duration {
	var e *Error
	if errors.As(err, &e) {
		if m := reWaitSeconds.FindStringSubmatch(e.Message + " " + e.Extra); m != nil {
			if n, convErr := strconv.Atoi(m[1]); convErr == nil && n > 0 && n < 600 {
				return time.Duration(n)*time.Second + 500*time.Millisecond
			}
		}
	}
	return 2 * time.Second
}

func commandName(cmd string) string {
	name, _, _ := strings.Cut(cmd, " ")
	return name
}
