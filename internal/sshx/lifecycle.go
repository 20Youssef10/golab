package sshx

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"

	"github.com/20Youssef10/golab/internal/logx"
)

// restoreDefaultSignalsHook restores the default disposition for the
// termination signals, undoing signal.Notify so a further signal kills the
// process instead of being relayed to a handler that has already run.
// Test seam; production code resets the real signals.
//
// E1/P2-2: this is ONLY the stand-alone library default. signal.Reset
// unregisters every Notify channel for the given signals — in the CLI
// that includes the root watcher's channel — so the CLI passes an
// OnSecondSignal callback instead and the root watcher stays the sole
// forceful-exit owner. Never call this on the CLI path.
var restoreDefaultSignalsHook = func() {
	signal.Reset(terminationSignals()...)
}

// Teardown wraps an idempotent teardown callback (--rm). It can be invoked
// concurrently from a signal handler and from the normal finally path; the
// callback runs at most once. Diagnostics go to stderr, never stdout, because
// in --proxy-mode stdout is the SSH byte stream.
type Teardown struct {
	once sync.Once
	fn   func(context.Context) error
	w    io.Writer
	err  error
}

// NewTeardown builds a Teardown. A nil fn is a no-op; a nil w writes to stderr.
func NewTeardown(fn func(context.Context) error, w io.Writer) *Teardown {
	if w == nil {
		w = os.Stderr
	}
	return &Teardown{fn: fn, w: w}
}

// Run invokes the callback at most once. Its error is reported as a stderr
// diagnostic and returned for callers that want it; it never masks the
// session's own exit code.
func (t *Teardown) Run(ctx context.Context) error {
	t.once.Do(func() {
		if t.fn == nil {
			return
		}
		t.err = t.fn(ctx)
		if t.err != nil {
			fmt.Fprintf(t.w, "[colab] --rm: failed to stop: %s\n",
				logx.Redact(t.err.Error()))
		}
	})
	return t.err
}

// restoreGate is an exactly-once holder for a cleanup function (the
// interactive terminal restore): it is invoked either by runInteractive's
// defer on normal return or by the second-signal escalation path,
// whichever happens first, and never twice per armed cycle. Registering
// after the gate has already fired (in the current cycle) runs the
// function immediately, so a late registration cannot leak a restore;
// restoring with nothing registered is a no-op that does not consume the
// gate. reset re-arms the gate for a new cycle (Runner.run calls it at
// entry, so a sequentially reused Runner's next interactive session gets
// a working gate instead of a spent one — P3-9). The zero value is
// ready. All methods are safe for concurrent use (the Windows
// console-close callback and the deferred restore can race). The
// registered function must not call back into the gate.
type restoreGate struct {
	mu       sync.Mutex
	fn       func()
	done     bool
	finished chan struct{}
}

// set registers fn. If the gate has already fired, fn runs immediately
// on the caller's goroutine.
func (g *restoreGate) set(fn func()) {
	if fn == nil {
		return
	}
	g.mu.Lock()
	if g.done {
		g.mu.Unlock()
		fn()
		return
	}
	g.fn = fn
	g.mu.Unlock()
}

// restore runs the registered function at most once. Concurrent callers
// wait for an in-flight invocation to complete, so a defer never returns
// (and the process never exits) while a racing escalation is still
// mid-restore.
func (g *restoreGate) restore() {
	g.mu.Lock()
	if g.done {
		finished := g.finished
		g.mu.Unlock()
		if finished != nil {
			<-finished
		}
		return
	}
	if g.fn == nil {
		g.mu.Unlock()
		return
	}
	fn := g.fn
	g.fn = nil
	g.done = true
	g.finished = make(chan struct{})
	finished := g.finished
	g.mu.Unlock()
	defer close(finished)
	fn()
}

// reset re-arms the gate for a new cycle: it clears the fired state so a
// later set+restore fires exactly once again (P3-9, Runner reuse). If a
// restore from the current cycle is still in flight, reset joins it —
// waits for its finished channel — before clearing, so two cycles'
// restore functions never run concurrently and a concurrent restore
// caller still observes exactly-once for the cycle it raced. A reset
// that loses a race with another reset (the finished channel it waited
// on is no longer the gate's) re-checks the new state and clears that
// cycle instead; reset is a start-of-run operation and callers must not
// race it with set for a new cycle they care about. The registered
// function must not call reset (it would join itself).
func (g *restoreGate) reset() {
	for {
		g.mu.Lock()
		if !g.done {
			g.fn = nil
			g.finished = nil
			g.mu.Unlock()
			return
		}
		finished := g.finished
		if finished == nil {
			g.done = false
			g.fn = nil
			g.mu.Unlock()
			return
		}
		g.mu.Unlock()
		<-finished // join the in-flight restore of this cycle
		g.mu.Lock()
		if g.finished == finished {
			g.fn = nil
			g.done = false
			g.finished = nil
			g.mu.Unlock()
			return
		}
		// Another reset re-armed and a new cycle claimed the gate while
		// we waited; loop and clear (joining that cycle if in flight).
		g.mu.Unlock()
	}
}

// InstallTerminationSignals routes SIGHUP/SIGTERM/SIGINT (and, on Windows,
// console-close events) to onSignal. OpenSSH ends a ProxyCommand with SIGHUP,
// so --rm must be driven through this path. The returned function stops the
// handlers and is safe to call repeatedly.
//
// Channel signals are dispatched serially, in arrival order, so onSignal
// must return promptly: the Runner's handler (terminationHandler) runs
// teardown on its own goroutine precisely so a second signal arriving
// during a slow teardown is observed — and escalated — without waiting
// for the teardown to finish (E1/P2-2). The Windows console-close
// callback, by contrast, may invoke onSignal concurrently from its own
// thread; handlers must be concurrency-safe.
func InstallTerminationSignals(onSignal func(os.Signal)) func() {
	signals := make(chan os.Signal, 4)
	signalNotify(signals, terminationSignals()...)
	stopConsole := installConsoleClose(func() { onSignal(nil) })

	done := make(chan struct{})
	var once sync.Once
	go func() {
		for {
			select {
			case s := <-signals:
				onSignal(s)
			case <-done:
				return
			}
		}
	}()
	return func() {
		once.Do(func() {
			close(done)
			signalStop(signals)
			stopConsole()
		})
	}
}
