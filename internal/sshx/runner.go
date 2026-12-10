package sshx

import (
	"context"
	"os"
	"sync/atomic"
	"time"
)

// signalTeardownTimeout bounds the context handed to teardown when it is
// driven by a termination signal (E1/P2-2(iii)): a slow --rm unassign
// must not be able to hang the graceful path forever on an unbounded
// context.Background(). Cooperative callbacks observe the deadline; the
// deferred normal-exit teardown in run keeps its Background context.
const signalTeardownTimeout = 15 * time.Second

// Run performs the whole connection: discover the key, open the WebSocket,
// dispatch by mode, and run --rm teardown on every exit path (including a
// termination signal).
//
// Exit codes mirror upstream: 2 for a local key error, 1 for a connection or
// handshake error, the remote status for `-- CMD`, 130 when a piped command is
// interrupted, and 0 for a clean interactive/proxy bridge.
//
// Proxy-abandon contract (E5/P3-1): in proxy mode, if ctx is cancelled
// while a bridge copy is blocked on an unowned Stdin reader or a full
// Stdout writer, bridgeProxy returns after a short grace (1 s) instead
// of hanging (B-01), leaving the blocked copy goroutine alive until the
// reader/writer unblocks. Diagnostics from that abandoned copy are
// suppressed by the ctx check in its report path, but a chunk already
// blocked inside Stdout.Write may still be delivered to Stdout when the
// writer unblocks, after Run has returned. Callers must therefore not
// reuse (or concurrently run another session over) the same
// Stdin/Stdout after a cancelled proxy run: construct a fresh Runner
// with fresh streams per run, as the CLI does. In the shipped CLI the
// process is exiting, so the abandoned goroutine dies with it.
func (r *Runner) Run(ctx context.Context) (int, error) {
	return r.run(ctx, nil)
}

// RunWithKey is Run with a caller-resolved key. Callers that must validate
// identity BEFORE any allocation (which spends money) resolve the key —
// explicit or discovered — once, up front, and pass the material through
// here, so a passphrase prompt or permission warning happens once rather
// than twice. A nil key resolves inside, exactly as Run does; that
// fallback is for direct library use only (the CLI always passes
// material, E2/P2-1). The proxy-abandon contract documented on Run
// applies equally here.
func (r *Runner) RunWithKey(ctx context.Context, prefetched *KeyMaterial) (int, error) {
	return r.run(ctx, prefetched)
}

func (r *Runner) run(ctx context.Context, prefetched *KeyMaterial) (int, error) {
	// P3-9: re-arm the terminal-restore gate for this run. Without this a
	// sequentially reused Runner's second interactive session would have
	// its restore fired immediately by set() (the gate was spent by the
	// first run), restoring the terminal at session start. reset joins
	// any still-in-flight restore from a previous run first. A fresh
	// Runner per command remains the norm (see the proxy-abandon contract
	// on Run); the residual root-watcher os.Exit(130) race documented
	// below is unchanged.
	r.terminalRestore.reset()

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	mode := NormalizeMode(r.cfg.Mode)
	if mode == ModeCmd && len(r.cfg.Command) == 0 {
		mode = ModeInteractive // bare `ssh --`
	}
	piped := !r.stdinTTY() || !r.stdoutTTY()

	teardown := NewTeardown(r.cfg.Teardown, r.cfg.Stderr)
	// Deferred finally-path teardown. On the signal path the handler's
	// goroutine may already be inside Teardown.Run; sync.Once makes this
	// call join that in-flight invocation (blocking until it completes)
	// instead of running the callback twice, so Run never returns before
	// a signal-driven --rm has finished.
	defer func() { _ = teardown.Run(context.Background()) }()

	// P3-3: the already-cancelled check runs AFTER the teardown defer
	// is installed, so a ctx cancelled before Run entry (e.g. a first
	// signal landing between allocation and Run) still honours --rm
	// teardown instead of returning before it. Signals are not
	// installed on this path: the run is already over.
	if err := ctx.Err(); err != nil {
		return r.interruptedExitCode(), nil
	}

	var interrupted atomic.Bool
	// Always install handlers: a piped `ssh -- CMD` must turn SIGINT into 130,
	// --rm needs SIGHUP, and interactive mode must restore the console.
	//
	// E1/P2-2 second-signal ownership: the escalation composed here
	// restores the terminal first (exactly-once with runInteractive's
	// defer, via terminalRestore), then invokes the caller's
	// Config.OnSecondSignal — or, stand-alone with no callback, restores
	// the default disposition. It never unregisters the CLI root
	// watcher's Notify channel: the root watcher (cli signalContext)
	// remains the only forceful-exit owner. Residual race, unchanged
	// from Wave A for every command: if the root watcher's os.Exit(130)
	// wins its goroutine race against this dispatch, no deferred restore
	// (including the terminal gate) runs — the user's terminal may be
	// left in raw mode on that path. Root.go deliberately does not know
	// sshx terminal state, so closing the race there would couple it to
	// session internals; the gate narrows the window to the root
	// watcher's scheduling latency instead.
	stopSignals := InstallTerminationSignals(terminationHandler(cancel, teardown, &interrupted, func() {
		r.terminalRestore.restore()
		if r.cfg.OnSecondSignal != nil {
			r.cfg.OnSecondSignal()
			return
		}
		restoreDefaultSignalsHook()
	}))
	defer stopSignals()

	var key KeyMaterial
	if prefetched != nil {
		key = *prefetched
	} else {
		resolved, err := ResolveKeyWithWriter(r.cfg.Identity, r.cfg.Stderr)
		if err != nil {
			return 2, err
		}
		key = resolved
	}
	hc := r.cfg.HTTPClient
	if hc == nil {
		hc = DefaultHTTPClient(r.cfg.HandshakeTimeout)
	}
	conn, err := DialWS(runCtx,
		BuildWSURL(r.cfg.ProxyURL, r.cfg.Token, mode, r.cfg.ClientAgent),
		key.PublicLine, r.cfg.ClientAgent, hc)
	if err != nil {
		return 1, err
	}
	defer conn.Close()

	var rc int
	switch mode {
	case ModeProxy:
		rc = bridgeProxy(runCtx, conn, r.cfg)
	case ModeCmd:
		rc, err = runCommand(runCtx, conn, key, r.cfg, piped)
	case ModeInteractive:
		rc, err = r.runInteractive(runCtx, conn, key, r.cfg)
	}
	if interrupted.Load() {
		if mode == ModeCmd && piped {
			return 130, nil
		}
		return 0, nil
	}
	return rc, err
}

// terminationHandler builds the signal callback for Runner.Run. Cancellation
// runs BEFORE teardown: a slow --rm callback must not delay unblocking the
// session (the callback is still exactly-once via Teardown's sync.Once, and
// Run's deferred teardown.Run waits for it).
//
// First-signal teardown runs on its own goroutine with a bounded context
// (signalTeardownTimeout) and the handler returns immediately (E1/P2-2):
// InstallTerminationSignals dispatches serially, so running a slow
// teardown inline would leave a second signal buffered and unobserved
// until the teardown finished. Cancellation still strictly precedes the
// teardown invocation — cancel() executes before the goroutine is
// spawned — so first-signal ordering semantics are unchanged.
//
// Second-signal escalation (audit 2026-12-09 P1-1 / B-01, unified by
// E1/P2-2): the first signal takes the graceful path; a second signal
// invokes onSecondSignal exactly once instead of being swallowed by
// signal.Notify forever, so the user never needs SIGKILL. A nil
// onSecondSignal selects the stand-alone default: restore the default
// disposition (restoreDefaultSignalsHook) so a further signal kills the
// process. The CLI instead passes a composed callback (see run) that
// restores the terminal and records the escalation without touching
// signal dispositions — the root watcher remains the only forceful-exit
// owner. The second press itself is consumed delivering the signal that
// triggers the escalation. Handler invocations from
// InstallTerminationSignals' channel are serial, but the Windows
// console-close callback arrives on its own thread, hence atomics.
func terminationHandler(cancel context.CancelFunc, teardown *Teardown, interrupted *atomic.Bool, onSecondSignal func()) func(os.Signal) {
	if onSecondSignal == nil {
		// Read the hook at escalation time so the test seam stays live.
		onSecondSignal = func() { restoreDefaultSignalsHook() }
	}
	var escalated atomic.Bool
	return func(os.Signal) {
		if interrupted.CompareAndSwap(false, true) {
			cancel()
			ctx, stop := context.WithTimeout(context.Background(), signalTeardownTimeout)
			go func() {
				defer stop()
				_ = teardown.Run(ctx)
			}()
			return
		}
		if escalated.CompareAndSwap(false, true) {
			onSecondSignal()
		}
	}
}

func (r *Runner) interruptedExitCode() int {
	mode := NormalizeMode(r.cfg.Mode)
	if mode == ModeCmd && (!r.stdinTTY() || !r.stdoutTTY()) {
		return 130
	}
	return 0
}
