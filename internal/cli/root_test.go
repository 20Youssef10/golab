package cli

// B-03 (audit 2026-12-09, WS3 P2-1): a signal-derived context is installed
// once at the cli.Execute root so every command's ctx is cancellable (Ctrl-C
// during `new` / ssh-auto-create / detach allocation must be able to unwind
// instead of orphaning a billable VM). The signal source is an injectable
// channel and the notify/stop pair are package seams, so these tests are
// fully deterministic: no real signal is ever sent to the test process here.

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func waitSignalCtxDone(t *testing.T, ctx context.Context) {
	t.Helper()
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("context was not cancelled")
	}
}

// First termination signal cancels; a second one force-exits.
func TestWatchTerminationSignalsFirstCancelsSecondForcesExit(t *testing.T) {
	sigs := make(chan os.Signal, 2)
	var forced atomic.Int32
	ctx, stop := watchTerminationSignals(context.Background(), sigs, func() { forced.Add(1) })
	defer stop()

	sigs <- os.Interrupt
	waitSignalCtxDone(t, ctx)
	if forced.Load() != 0 {
		t.Fatal("first signal force-exited; want graceful cancellation only")
	}

	sigs <- os.Interrupt
	deadline := time.Now().Add(10 * time.Second)
	for forced.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("second signal did not force exit")
		}
		time.Sleep(time.Millisecond)
	}
}

// Stopping without any signal cancels the context, is idempotent, joins the
// watcher goroutine (stop does not return until it has exited), and a late
// signal afterwards has no listener left to force-exit through.
func TestWatchTerminationSignalsStopWithoutSignal(t *testing.T) {
	sigs := make(chan os.Signal, 2)
	var forced atomic.Int32
	ctx, stop := watchTerminationSignals(context.Background(), sigs, func() { forced.Add(1) })

	stop()
	stop() // idempotent: must neither panic nor deadlock
	if ctx.Err() == nil {
		t.Fatal("stop left context live; want cancelled")
	}
	sigs <- os.Interrupt
	if forced.Load() != 0 {
		t.Fatal("signal after stop force-exited; watcher should be gone")
	}
}

// A pre-cancelled parent routes cancellation straight to the derived ctx
// (Execute with an already-cancelled ctx must not resurrect it).
func TestWatchTerminationSignalsPreCancelledParent(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	cancel()
	sigs := make(chan os.Signal, 2)
	ctx, stop := watchTerminationSignals(parent, sigs, func() {})
	defer stop()
	if ctx.Err() == nil {
		t.Fatal("derived ctx live despite pre-cancelled parent")
	}
}

// signalContext registers exactly one termination channel (via the notify
// seam), cancels on signal, and stop unregisters it exactly once.
func TestSignalContextRegistersAndStops(t *testing.T) {
	captured := make(chan chan<- os.Signal, 1)
	var stopCalls atomic.Int32
	var stopped chan<- os.Signal
	origNotify, origStop := notifyTerminationSignals, stopTerminationSignals
	notifyTerminationSignals = func(ch chan<- os.Signal) { captured <- ch }
	stopTerminationSignals = func(ch chan<- os.Signal) { stopCalls.Add(1); stopped = ch }
	t.Cleanup(func() { notifyTerminationSignals, stopTerminationSignals = origNotify, origStop })

	ctx, stop := signalContext(context.Background())
	var sigCh chan<- os.Signal
	select {
	case sigCh = <-captured:
	case <-time.After(10 * time.Second):
		t.Fatal("signalContext did not register a termination channel")
	}
	sigCh <- os.Interrupt
	waitSignalCtxDone(t, ctx)

	stop()
	stop()
	if stopCalls.Load() != 1 {
		t.Fatalf("stopTerminationSignals called %d times, want 1", stopCalls.Load())
	}
	if stopped == nil {
		t.Fatal("stopTerminationSignals never received the registered channel")
	}
}

// End-to-end at the execute() root: a command blocking on its context
// (`status --watch` here, via the watchLoopFn seam) is cancelled when the
// root signal channel receives a termination signal, and execute returns
// promptly instead of hanging.
func TestExecuteRoutesSignalToCommandContext(t *testing.T) {
	captured := make(chan chan<- os.Signal, 1)
	origNotify, origStop := notifyTerminationSignals, stopTerminationSignals
	notifyTerminationSignals = func(ch chan<- os.Signal) { captured <- ch }
	stopTerminationSignals = func(chan<- os.Signal) {}
	t.Cleanup(func() { notifyTerminationSignals, stopTerminationSignals = origNotify, origStop })

	origWatch := watchLoopFn
	watchLoopFn = func(ctx context.Context, _ time.Duration, _ int, _ func(context.Context) error) error {
		<-ctx.Done()
		return ctx.Err()
	}
	t.Cleanup(func() { watchLoopFn = origWatch })

	h := newHarness(t)
	done := make(chan int, 1)
	go func() {
		ctx := WithDeps(context.Background(), h.deps)
		done <- execute(ctx, []string{"status", "--watch", "--interval", "1h"}, strings.NewReader(""), &h.stdout, &h.stderr)
	}()

	var sigCh chan<- os.Signal
	select {
	case sigCh = <-captured:
	case <-time.After(10 * time.Second):
		t.Fatal("execute did not install root signal handling")
	}
	sigCh <- os.Interrupt

	select {
	case code := <-done:
		if code == 0 {
			t.Fatalf("execute returned 0 after signal cancellation; stderr=%q", h.stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("execute did not return after root signal cancellation")
	}
}
