package sshx

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/testutil/fakesshd"
)

// Ports upstream tests/test_ssh_lifecycle.py::test_proxy_mode_rm_teardown_idempotent
// and tests/test_windows_ssh.py::test_rm_handlers_without_sighup.
func TestTeardownIdempotent(t *testing.T) {
	var calls atomic.Int32
	var w bytes.Buffer
	td := NewTeardown(func(context.Context) error {
		calls.Add(1)
		return errors.New("best-effort failure")
	}, &w)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = td.Run(context.Background())
		}()
	}
	wg.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("teardown called %d times; want 1", got)
	}
	if !strings.Contains(w.String(), "failed to stop") {
		t.Fatalf("teardown error must be a stderr diagnostic: %q", w.String())
	}
}

// Ports upstream tests/test_ssh_lifecycle.py::test_proxy_mode_rm_teardown_idempotent
// (signal path + finally path) and test_ssh_autocreate.py::test_proxy_mode_signal_handler_installation.
func TestTerminationSignalsTriggerTeardownOnce(t *testing.T) {
	if os.Getenv("COLAB_TEST_NO_SIGNALS") == "1" {
		t.Skip("signals not supported in this environment")
	}
	var calls atomic.Int32
	var w bytes.Buffer
	td := NewTeardown(func(context.Context) error {
		calls.Add(1)
		return nil
	}, &w)
	gotSignal := make(chan os.Signal, 1)
	stop := InstallTerminationSignals(func(s os.Signal) {
		_ = td.Run(context.Background())
		gotSignal <- s
	})
	defer stop()

	// SIGHUP is how OpenSSH ends a ProxyCommand (upstream comment).
	p, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Signal(syscall.SIGHUP); err != nil {
		t.Skipf("cannot send SIGHUP: %v", err)
	}
	select {
	case <-gotSignal:
	case <-time.After(3 * time.Second):
		t.Fatal("SIGHUP handler not invoked")
	}
	_ = td.Run(context.Background()) // the finally path
	if got := calls.Load(); got != 1 {
		t.Fatalf("teardown called %d times; want 1", got)
	}
}

// Ports upstream tests/test_ssh_lifecycle.py::test_proxy_mode_rm_stops_even_if_bridge_raises.
func TestTeardownRunsOnBridgeFailure(t *testing.T) {
	srv := newFakeServer(t, fakesshd.Options{Failure: &fakesshd.Failure{Status: 401, Body: ""}})
	var calls atomic.Int32
	var errBuf bytes.Buffer
	_, err := newRunner(t, Config{
		ProxyURL: srv.URL(), Token: logx.NewSecret("TOK"), Mode: ModeProxy,
		Identity: writePub(t, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIuser host"),
		Stdin:    strings.NewReader(""), Stdout: &bytes.Buffer{},
		Stderr:   &errBuf,
		Teardown: func(context.Context) error { calls.Add(1); return nil },
	}).Run(context.Background())
	if err == nil {
		t.Fatal("want handshake error")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("teardown called %d times on failure; want 1", got)
	}
}

// Ports upstream tests/test_ssh_lifecycle.py::test_proxy_mode_rm_stops_reused_session:
// --proxy-mode --rm stops the bridged session on disconnect even when reused.
func TestRunnerTeardownOnNormalExit(t *testing.T) {
	srv := newFakeServer(t, fakesshd.Options{})
	var calls atomic.Int32
	rc, err := newRunner(t, Config{
		ProxyURL: srv.URL(), Token: logx.NewSecret("TOK"), Mode: ModeProxy,
		Identity: writePub(t, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIuser host"),
		Stdin:    strings.NewReader(""), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{},
		Teardown: func(context.Context) error { calls.Add(1); return nil },
	}).Run(context.Background())
	if err != nil || rc != 0 {
		t.Fatalf("Run = %d,%v", rc, err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("teardown called %d times; want 1", got)
	}
}

// P3-3: a ctx already cancelled at Run entry must still run --rm
// teardown. Previously the entry check returned before the teardown
// defer was installed, so a first signal landing between allocation
// and Run leaked a billable session that --rm should have stopped.
func TestPreCancelledContextStillRunsTeardown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancelled before Run entry, as if a signal landed just before it
	var calls atomic.Int32
	rc, err := newRunner(t, Config{
		ProxyURL: "http://127.0.0.1:1", Token: logx.NewSecret("TOK"), Mode: ModeProxy,
		Identity: writePub(t, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIuser host"),
		Stdin:    strings.NewReader(""), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{},
		Teardown: func(context.Context) error { calls.Add(1); return nil },
	}).Run(ctx)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rc != 0 {
		t.Fatalf("rc = %d; want 0 for a cancelled proxy run", rc)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("teardown calls = %d; want 1 (--rm honoured despite pre-cancelled ctx)", got)
	}
}

// Ports upstream tests/test_ssh_cmd.py (130 on interrupt while piped).
func TestInterruptWhilePipedReturns130(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // simulate SIGINT -> cancellation before connect
	rc, err := newRunner(t, Config{
		ProxyURL: "http://127.0.0.1:1", Token: logx.NewSecret("TOK"), Mode: ModeCmd,
		Identity: writePub(t, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIuser host"),
		Command:  []string{"true"}, Stdin: strings.NewReader(""),
		Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{},
		StdinTTY: boolPtr(false), StdoutTTY: boolPtr(false),
	}).Run(ctx)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rc != 130 {
		t.Fatalf("exit code = %d; want 130", rc)
	}
}

// Regression (audit 2026-12-09 P1-1 / B-01, unified by E1/P2-2): the first
// termination signal cancels and tears down gracefully; a SECOND signal
// must escalate exactly once. With a nil onSecondSignal callback the
// stand-alone default applies (restore the default disposition so a
// further signal kills the process instead of being swallowed by
// signal.Notify forever — previously repeat Ctrl-C did nothing and
// SIGKILL was required). First-signal teardown now runs on its own
// goroutine, so the test waits for it to complete before escalating.
func TestTerminationHandlerSecondSignalRestoresDefault(t *testing.T) {
	var escalations atomic.Int32
	orig := restoreDefaultSignalsHook
	restoreDefaultSignalsHook = func() { escalations.Add(1) }
	defer func() { restoreDefaultSignalsHook = orig }()

	var cancelled, interrupted atomic.Bool
	teardownDone := make(chan struct{}, 1)
	td := NewTeardown(func(context.Context) error {
		teardownDone <- struct{}{}
		return nil
	}, &bytes.Buffer{})
	h := terminationHandler(func() { cancelled.Store(true) }, td, &interrupted, nil)

	h(syscall.SIGINT) // first signal: graceful cancel + teardown
	if got := escalations.Load(); got != 0 {
		t.Fatalf("escalations after first signal = %d; want 0", got)
	}
	if !cancelled.Load() || !interrupted.Load() {
		t.Fatalf("first signal did not cancel/interrupt: cancelled=%v interrupted=%v",
			cancelled.Load(), interrupted.Load())
	}
	select {
	case <-teardownDone:
	case <-time.After(3 * time.Second):
		t.Fatal("first-signal teardown did not run")
	}

	h(syscall.SIGINT) // second signal: restore default behaviour
	if got := escalations.Load(); got != 1 {
		t.Fatalf("escalations after second signal = %d; want 1", got)
	}

	h(syscall.SIGINT) // further signals: default disposition now applies; no repeat escalation
	if got := escalations.Load(); got != 1 {
		t.Fatalf("escalations after third signal = %d; want 1", got)
	}
}

// E1/P2-2: with a caller-supplied onSecondSignal callback, a second signal
// arriving DURING a slow (gated) first-signal teardown is observed
// promptly — exactly one escalation — without waiting for the teardown,
// and the stand-alone signal.Reset default is NOT invoked (it would
// unregister the caller's own watcher). The handler's teardown context
// carries the 15 s bound, and the teardown still runs exactly once
// (the async goroutine joined via Teardown's sync.Once).
func TestTerminationHandlerSecondSignalDuringGatedTeardown(t *testing.T) {
	var resets atomic.Int32
	orig := restoreDefaultSignalsHook
	restoreDefaultSignalsHook = func() { resets.Add(1) }
	defer func() { restoreDefaultSignalsHook = orig }()

	var escalations atomic.Int32
	var cancelled, interrupted atomic.Bool
	gate := make(chan struct{})
	teardownStarted := make(chan struct{}, 1)
	teardownDone := make(chan struct{}, 1)
	var teardownCalls atomic.Int32
	var ctxRemaining time.Duration
	var ctxHasDeadline atomic.Bool
	td := NewTeardown(func(ctx context.Context) error {
		teardownCalls.Add(1)
		if dl, ok := ctx.Deadline(); ok {
			ctxHasDeadline.Store(true)
			ctxRemaining = time.Until(dl)
		}
		teardownStarted <- struct{}{}
		<-gate // hold the teardown open while the test escalates
		teardownDone <- struct{}{}
		return nil
	}, &bytes.Buffer{})
	h := terminationHandler(func() { cancelled.Store(true) }, td, &interrupted, func() {
		escalations.Add(1)
	})

	h(syscall.SIGINT) // first signal: cancel now, teardown gated in background
	select {
	case <-teardownStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first-signal teardown did not start")
	}
	if !cancelled.Load() || !interrupted.Load() {
		t.Fatalf("first signal did not cancel/interrupt: cancelled=%v interrupted=%v",
			cancelled.Load(), interrupted.Load())
	}

	h(syscall.SIGINT) // second signal during gated teardown: prompt escalation
	if got := escalations.Load(); got != 1 {
		t.Fatalf("escalations during gated teardown = %d; want 1", got)
	}
	h(syscall.SIGINT) // third signal: no repeat escalation
	if got := escalations.Load(); got != 1 {
		t.Fatalf("escalations after third signal = %d; want 1", got)
	}
	if got := resets.Load(); got != 0 {
		t.Fatalf("signal.Reset default invoked %d times with a callback supplied; want 0", got)
	}
	select {
	case <-teardownDone:
		t.Fatal("teardown finished before the gate opened")
	default:
	}

	close(gate)
	select {
	case <-teardownDone:
	case <-time.After(3 * time.Second):
		t.Fatal("gated teardown did not finish after gate opened")
	}
	// The finally path joins the completed invocation instead of re-running.
	_ = td.Run(context.Background())
	if got := teardownCalls.Load(); got != 1 {
		t.Fatalf("teardown calls = %d; want 1", got)
	}
	if !ctxHasDeadline.Load() {
		t.Fatal("handler teardown ctx has no deadline; want the 15s bound")
	}
	if ctxRemaining <= 0 || ctxRemaining > signalTeardownTimeout {
		t.Fatalf("handler teardown ctx remaining = %v; want within (0, %v]", ctxRemaining, signalTeardownTimeout)
	}
}

// E1/P2-2(iv): the terminal-restore gate shared by runInteractive's defer
// and the escalation path fires exactly once under concurrency, a restore
// with nothing registered does not consume the gate, and a registration
// after the gate fired runs immediately (no leaked restore).
func TestRestoreGateExactlyOnce(t *testing.T) {
	var gate restoreGate
	gate.restore() // nothing registered: no-op, gate stays live
	var calls atomic.Int32
	gate.set(func() { calls.Add(1) })
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			gate.restore()
		}()
	}
	wg.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("restore calls = %d; want 1", got)
	}
	var late atomic.Int32
	gate.set(func() { late.Add(1) })
	if got := late.Load(); got != 1 {
		t.Fatalf("late registration ran %d times; want 1 (immediately)", got)
	}
	gate.restore()
	if got := calls.Load() + late.Load(); got != 2 {
		t.Fatalf("total restore calls = %d; want 2 (one per registration)", got)
	}
}

// P3-9 regression: reset re-arms a spent gate so the same Runner value can
// run again — the second cycle's set+restore fires its function once more
// (restore count 2), instead of set() firing immediately against the
// spent gate and restore() becoming a no-op.
func TestRestoreGateResetRearms(t *testing.T) {
	var gate restoreGate
	var calls atomic.Int32
	gate.set(func() { calls.Add(1) })
	gate.restore()
	gate.restore()
	if got := calls.Load(); got != 1 {
		t.Fatalf("first-cycle restore calls = %d; want 1", got)
	}

	gate.reset()
	gate.set(func() { calls.Add(1) })
	if got := calls.Load(); got != 1 {
		t.Fatalf("second-cycle set() fired immediately (%d calls); want deferred until restore", got)
	}
	gate.restore()
	gate.restore()
	if got := calls.Load(); got != 2 {
		t.Fatalf("restore calls after reset+second cycle = %d; want 2 (once per cycle)", got)
	}
}

// P3-9: a restore still in flight when reset is called is joined by reset
// before the gate re-arms, and concurrent restore callers racing the
// reset still observe exactly-once for the cycle they raced — the restore
// function runs once, never concurrently across cycles.
func TestRestoreGateResetJoinsInFlightRestore(t *testing.T) {
	var gate restoreGate
	var calls atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	gate.set(func() {
		calls.Add(1)
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release // hold the restore in flight
	})

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		gate.restore()
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("restore function was never entered")
	}

	resetDone := make(chan struct{})
	go func() {
		defer close(resetDone)
		gate.reset()
	}()
	// Concurrent restore callers race the reset: they must wait on the
	// same finished channel and return without re-firing.
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			gate.restore()
		}()
	}
	select {
	case <-resetDone:
		t.Fatal("reset returned while a restore was still in flight; want it to join the cycle")
	case <-time.After(100 * time.Millisecond):
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("restore calls during reset race = %d; want exactly 1 for the cycle", got)
	}

	close(release)
	select {
	case <-resetDone:
	case <-time.After(2 * time.Second):
		t.Fatal("reset did not return after the in-flight restore finished")
	}
	wg.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("restore calls = %d; want exactly 1 for the raced cycle", got)
	}

	// The re-armed gate fires once more for the next cycle.
	gate.set(func() { calls.Add(1) })
	gate.restore()
	if got := calls.Load(); got != 2 {
		t.Fatalf("restore calls after reset cycle = %d; want 2 (once per cycle)", got)
	}
}

func TestInstallTerminationSignalsStopIsIdempotent(t *testing.T) {
	stop := InstallTerminationSignals(func(os.Signal) {})
	stop()
	stop()
}
