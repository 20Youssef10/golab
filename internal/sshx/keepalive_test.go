package sshx

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/testutil/fakesshd"
)

// delayedEOFReader blocks in Read for the delay given to
// newDelayedEOFReader, then returns EOF. It keeps stdin open (no
// instant EOF ending the session) without deadlocking Session.Wait,
// which waits for the stdin copy goroutine blocked in Read.
type delayedEOFReader struct {
	done chan struct{}
}

func newDelayedEOFReader(delay time.Duration) *delayedEOFReader {
	r := &delayedEOFReader{done: make(chan struct{})}
	go func() {
		time.Sleep(delay)
		close(r.done)
	}()
	return r
}

func (r *delayedEOFReader) Read([]byte) (int, error) {
	<-r.done
	return 0, io.EOF
}

// countKeepalives returns how many keepalive@openssh.com global requests
// the fake recorded.
func countKeepalives(srv *fakesshd.Server) int {
	n := 0
	for _, ev := range srv.Events() {
		if ev.Type == "global-request" && ev.Name == "keepalive@openssh.com" {
			n++
		}
	}
	return n
}

// E6: with KeepAliveInterval set, the embedded client sends
// keepalive@openssh.com global requests (wantReply) at cadence for the
// life of a held interactive session.
func TestKeepAliveSendsAtCadence(t *testing.T) {
	srv := newFakeServer(t, fakesshd.Options{Banner: []byte("x"), ShellHold: 300 * time.Millisecond})
	// Delayed-EOF stdin (not instant EOF) keeps the session held for
	// ShellHold so the keepalive cadence, not an instant stdin EOF,
	// bounds it; EOF eventually arrives so Session.Wait cannot hang.
	_, err := newRunner(t, Config{
		ProxyURL: srv.URL(), Token: logx.NewSecret("TOK"), Mode: ModeInteractive,
		Identity:          writeKey(t),
		Stdin:             newDelayedEOFReader(600 * time.Millisecond),
		Stdout:            &bytes.Buffer{},
		Stderr:            &bytes.Buffer{},
		KeepAliveInterval: 10 * time.Millisecond,
	}).Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := countKeepalives(srv); got < 3 {
		t.Fatalf("keepalive global requests = %d; want >= 3 in a 300ms held session at 10ms cadence (events: %+v)", got, srv.Events())
	}
}

// E6: a responder that fails every global request closes the session
// after repeated (≥2) failures instead of hanging until a keypress or
// the shell hold expires: Run unwinds promptly even though the fake
// shell would hold for 10 s.
func TestKeepAliveFailingResponderClosesSession(t *testing.T) {
	srv := newFakeServer(t, fakesshd.Options{
		Banner:             []byte("x"),
		ShellHold:          10 * time.Second,
		FailGlobalRequests: true,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		_, _ = newRunner(t, Config{
			ProxyURL: srv.URL(), Token: logx.NewSecret("TOK"), Mode: ModeInteractive,
			Identity:          writeKey(t),
			Stdin:             newDelayedEOFReader(600 * time.Millisecond),
			Stdout:            &bytes.Buffer{},
			Stderr:            &bytes.Buffer{},
			KeepAliveInterval: 10 * time.Millisecond,
		}).Run(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not unwind after repeated keepalive failures")
	}
	if got := countKeepalives(srv); got < 2 {
		t.Fatalf("keepalive attempts before close = %d; want >= 2 (events: %+v)", got, srv.Events())
	}
}

// E6 default: KeepAliveInterval zero (unset) sends no global requests
// at all, matching OpenSSH's default-off behaviour.
func TestKeepAliveOffByDefault(t *testing.T) {
	srv := newFakeServer(t, fakesshd.Options{Banner: []byte("x"), ShellHold: 100 * time.Millisecond})
	_, err := newRunner(t, Config{
		ProxyURL: srv.URL(), Token: logx.NewSecret("TOK"), Mode: ModeInteractive,
		Identity: writeKey(t),
		Stdin:    strings.NewReader(""),
		Stdout:   &bytes.Buffer{},
		Stderr:   &bytes.Buffer{},
	}).Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := countKeepalives(srv); got != 0 {
		t.Fatalf("keepalive global requests with default config = %d; want 0", got)
	}
}
