package sshx

import (
	"context"
	"os"
	"sync/atomic"
)

// Run performs the whole connection: discover the key, open the WebSocket,
// dispatch by mode, and run --rm teardown on every exit path (including a
// termination signal).
//
// Exit codes mirror upstream: 2 for a local key error, 1 for a connection or
// handshake error, the remote status for `-- CMD`, 130 when a piped command is
// interrupted, and 0 for a clean interactive/proxy bridge.
func (r *Runner) Run(ctx context.Context) (int, error) {
	return r.run(ctx, nil)
}

// RunWithKey is Run with a caller-resolved key. Callers that must validate
// --identity BEFORE any allocation (which spends money) resolve the key
// once, up front, and pass the material through here, so a passphrase
// prompt or permission warning happens once rather than twice. A nil key
// resolves inside, exactly as Run does.
func (r *Runner) RunWithKey(ctx context.Context, prefetched *KeyMaterial) (int, error) {
	return r.run(ctx, prefetched)
}

func (r *Runner) run(ctx context.Context, prefetched *KeyMaterial) (int, error) {
	if err := ctx.Err(); err != nil {
		return r.interruptedExitCode(), nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	mode := NormalizeMode(r.cfg.Mode)
	if mode == ModeCmd && len(r.cfg.Command) == 0 {
		mode = ModeInteractive // bare `ssh --`
	}
	piped := !r.stdinTTY() || !r.stdoutTTY()

	teardown := NewTeardown(r.cfg.Teardown, r.cfg.Stderr)
	defer func() { _ = teardown.Run(context.Background()) }()

	var interrupted atomic.Bool
	// Always install handlers: a piped `ssh -- CMD` must turn SIGINT into 130,
	// --rm needs SIGHUP, and interactive mode must restore the console.
	stopSignals := InstallTerminationSignals(terminationHandler(cancel, teardown, &interrupted))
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
		rc, err = runInteractive(runCtx, conn, key, r.cfg)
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
// Second-signal escalation (audit 2026-12-09 P1-1 / B-01): the first signal
// takes the graceful path; a second signal restores the default disposition
// instead of being swallowed by signal.Notify forever, so a further signal
// kills the process (the user never needs SIGKILL). The second press itself
// is consumed delivering the signal that triggers the restore. Handler
// invocations from InstallTerminationSignals are serial, but the Windows
// console-close callback arrives on its own thread, hence atomics.
func terminationHandler(cancel context.CancelFunc, teardown *Teardown, interrupted *atomic.Bool) func(os.Signal) {
	var escalated atomic.Bool
	return func(os.Signal) {
		if escalated.Load() {
			return
		}
		if !interrupted.CompareAndSwap(false, true) {
			if escalated.CompareAndSwap(false, true) {
				restoreDefaultSignalsHook()
			}
			return
		}
		cancel()
		_ = teardown.Run(context.Background())
	}
}

func (r *Runner) interruptedExitCode() int {
	mode := NormalizeMode(r.cfg.Mode)
	if mode == ModeCmd && (!r.stdinTTY() || !r.stdoutTTY()) {
		return 130
	}
	return 0
}
