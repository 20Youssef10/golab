package sshx

import (
	"context"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/testutil/fakesshd"
)

// Ports upstream tests/test_ssh.py::test_bridge_proxy_mode_pumps_ws_to_stdout
// and ::test_bridge_proxy_mode_pumps_stdin_to_ws: the proxy bridge must be
// byte-exact in both directions, with no framing or transformation.
func TestProxyBridgeByteExact(t *testing.T) {
	srv := newFakeServer(t, fakesshd.Options{Echo: true})
	var out, errBuf syncBuffer
	gate := make(chan struct{})
	stdin := &gatedReader{data: []byte("ping \x00 hello\n"), gate: gate}
	type result struct {
		rc  int
		err error
	}
	runner := newRunner(t, Config{
		ProxyURL: srv.URL(), Token: logx.NewSecret("TOK"), Mode: ModeProxy,
		Identity: writePub(t, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIuser host"),
		Stdin:    stdin, Stdout: &out, Stderr: &errBuf,
	})
	done := make(chan result, 1)
	go func() {
		rc, err := runner.Run(context.Background())
		done <- result{rc, err}
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && out.Len() < len("ping \x00 hello\n") {
		time.Sleep(5 * time.Millisecond)
	}
	close(gate)
	res := <-done
	if res.err != nil {
		t.Fatalf("Run: %v", res.err)
	}
	if res.rc != 0 {
		t.Fatalf("rc = %d", res.rc)
	}
	if out.String() != "ping \x00 hello\n" {
		t.Fatalf("stdout = %q; want byte-exact echo", out.String())
	}
}

// gatedReader yields its data, then blocks until gate closes before EOF. It
// keeps the stdin side of the proxy bridge open long enough for the echo to
// come back (closing stdin early is what OpenSSH's ProxyCommand would do on a
// real connection, but races this in-process echo test).
type gatedReader struct {
	data []byte
	gate <-chan struct{}
}

func (g *gatedReader) Read(p []byte) (int, error) {
	if len(g.data) > 0 {
		n := copy(p, g.data)
		g.data = g.data[n:]
		return n, nil
	}
	<-g.gate
	return 0, io.EOF
}

// Ports docs/02 §4: text frames received are treated as bytes; close ⇒ EOF.
func TestProxyBridgeTextFramesAndClose(t *testing.T) {
	srv := newFakeServer(t, fakesshd.Options{
		Echo:       true,
		InjectText: [][]byte{[]byte("TEXTMARK")},
	})
	var out syncBuffer
	gate := make(chan struct{})
	runner := newRunner(t, Config{
		ProxyURL: srv.URL(), Token: logx.NewSecret("TOK"), Mode: ModeProxy,
		Identity: writePub(t, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIuser host"),
		Stdin:    &gatedReader{gate: gate}, Stdout: &out, Stderr: &syncBuffer{},
	})
	type result struct {
		rc  int
		err error
	}
	done := make(chan result, 1)
	go func() {
		rc, err := runner.Run(context.Background())
		done <- result{rc, err}
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(out.String(), "TEXTMARK") {
		time.Sleep(5 * time.Millisecond)
	}
	close(gate)
	res := <-done
	if res.err != nil {
		t.Fatalf("Run: %v", res.err)
	}
	if res.rc != 0 {
		t.Fatalf("rc = %d", res.rc)
	}
	if !strings.Contains(out.String(), "TEXTMARK") {
		t.Fatalf("text frame not treated as bytes: stdout = %q", out.String())
	}
}

// Regression (audit 2026-12-09 P1-1 / B-01): cancelling the context must
// return promptly even when the stdin copy is blocked in Read on an unowned
// reader that closing the conn cannot unblock. Before the fix, bridgeProxy
// waited indefinitely for both copy goroutines on the ctx.Done path, so a
// blocked stdin hung the process past SIGINT/SIGTERM/SIGHUP. The existing
// gated-reader tests only ever unblock stdin via the gate, never via
// cancellation, which is why this was untested.
func TestProxyBridgeCancelWithBlockedStdinReturnsPromptly(t *testing.T) {
	client, server := net.Pipe()
	defer func() { _ = server.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	gate := make(chan struct{})
	// Release the blocked stdin copy at test end so its goroutine can exit
	// (the package goleak gate runs in TestMain).
	defer close(gate)
	var out, errBuf syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- bridgeProxy(ctx, client, Config{
			Stdin: &gatedReader{gate: gate}, Stdout: &out, Stderr: &errBuf,
		})
	}()
	// Let the stdin copy block in Read before cancelling, so the cancel
	// path is exercised against a genuinely blocked reader.
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case rc := <-done:
		if rc != 0 {
			t.Fatalf("bridgeProxy rc = %d; want 0", rc)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("bridgeProxy did not return promptly on cancel with blocked stdin")
	}
}

// gatedWriter blocks in Write until gate closes, then records the bytes.
// entered is closed on the first Write so tests can cancel against a
// genuinely blocked writer instead of racing a sleep.
type gatedWriter struct {
	gate    <-chan struct{}
	entered chan struct{}
	once    sync.Once
	mu      sync.Mutex
	data    []byte
}

func (g *gatedWriter) Write(p []byte) (int, error) {
	g.once.Do(func() { close(g.entered) })
	<-g.gate
	g.mu.Lock()
	defer g.mu.Unlock()
	g.data = append(g.data, p...)
	return len(p), nil
}

func (g *gatedWriter) String() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return string(g.data)
}

// E5/P3-1 mirror of the stdin-blocked regression above, in the symmetric
// direction: cancelling while the conn-to-stdout copy is blocked writing
// a full stdout pipe must also return promptly (grace then abandon), not
// hang. The abandoned copy exits once the gate releases it at test end.
func TestProxyBridgeCancelWithBlockedStdoutReturnsPromptly(t *testing.T) {
	client, server := net.Pipe()
	defer func() { _ = server.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	gate := make(chan struct{})
	defer close(gate) // release the blocked stdout copy at test end (goleak)
	stdinGate := make(chan struct{})
	defer close(stdinGate)
	gw := &gatedWriter{gate: gate, entered: make(chan struct{})}
	var errBuf syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- bridgeProxy(ctx, client, Config{
			Stdin: &gatedReader{gate: stdinGate}, Stdout: gw, Stderr: &errBuf,
		})
	}()
	// One chunk server->bridge->stdout; the stdout copy blocks in Write.
	go func() { _, _ = server.Write([]byte("chunk")) }()
	select {
	case <-gw.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("bridge stdout copy never blocked in Write")
	}
	cancel()
	select {
	case rc := <-done:
		if rc != 0 {
			t.Fatalf("bridgeProxy rc = %d; want 0", rc)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("bridgeProxy did not return promptly on cancel with blocked stdout")
	}
}

// E5/P3-1 embedder-style contract: after a cancelled proxy run abandons
// its blocked stdout copy, a second run with fresh streams (a fresh
// Runner, as the CLI constructs per invocation) completes byte-exactly
// and is not disturbed by the abandoned goroutine. The abandoned chunk
// is only delivered to the first writer when its gate opens at test
// end — which is exactly why the contract on Runner.Run forbids reusing
// the first run's streams.
func TestProxyBridgeSequentialRunsAfterAbandon(t *testing.T) {
	client, server := net.Pipe()
	defer func() { _ = server.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	gate := make(chan struct{})
	stdinGate := make(chan struct{})
	// Both gates open at test end, releasing the abandoned copies.
	defer close(gate)
	defer close(stdinGate)
	gw := &gatedWriter{gate: gate, entered: make(chan struct{})}
	var errBuf syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- bridgeProxy(ctx, client, Config{
			Stdin: &gatedReader{gate: stdinGate}, Stdout: gw, Stderr: &errBuf,
		})
	}()
	go func() { _, _ = server.Write([]byte("chunk")) }()
	select {
	case <-gw.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("first bridge stdout copy never blocked in Write")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("first bridgeProxy did not return promptly on cancel")
	}

	// Second run: fresh Runner and fresh streams against the echo fake.
	srv := newFakeServer(t, fakesshd.Options{Echo: true})
	var out syncBuffer
	gate2 := make(chan struct{})
	runner := newRunner(t, Config{
		ProxyURL: srv.URL(), Token: logx.NewSecret("TOK"), Mode: ModeProxy,
		Identity: writePub(t, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIuser host"),
		Stdin:    &gatedReader{data: []byte("second\n"), gate: gate2},
		Stdout:   &out, Stderr: &syncBuffer{},
	})
	type result struct {
		rc  int
		err error
	}
	done2 := make(chan result, 1)
	go func() {
		rc, err := runner.Run(context.Background())
		done2 <- result{rc, err}
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && out.Len() < len("second\n") {
		time.Sleep(5 * time.Millisecond)
	}
	close(gate2)
	res := <-done2
	if res.err != nil {
		t.Fatalf("second Run: %v", res.err)
	}
	if res.rc != 0 {
		t.Fatalf("second Run rc = %d; want 0", res.rc)
	}
	if out.String() != "second\n" {
		t.Fatalf("second run stdout = %q; want byte-exact echo", out.String())
	}
	if got := gw.String(); got != "" {
		t.Fatalf("abandoned first writer received %q before its gate opened; want nothing yet", got)
	}
}

// No upstream equivalent: upstream disables host-key checking (ADR-005).
// §4.12 replaces accept-any with TOFU: an unpinned host is trusted on first
// use and recorded, so a fresh runtime still connects.
func TestHostKeyPolicyTrustsFirstUse(t *testing.T) {
	cfg := sshClientConfigForTest()
	if cfg.HostKeyCallback == nil {
		t.Fatal("HostKeyCallback must be set")
	}
	_, pub, err := ed25519KeyForTest()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.HostKeyCallback("colab-runtime:22", &net.TCPAddr{}, pub); err != nil {
		t.Fatalf("first-use host key rejected: %v", err)
	}
}
