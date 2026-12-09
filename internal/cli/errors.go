package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/20Youssef10/golab/internal/auth"
	"github.com/20Youssef10/golab/internal/colabapi"
	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/runtime"
	"github.com/20Youssef10/golab/internal/state"
)

// ErrNoPendingExecution means `resume` was invoked for a session that has no
// interrupted execution recorded. It is a typed prerequisite failure so callers
// never string-match the diagnostic.
var ErrNoPendingExecution = errors.New("no pending execution")

// exitError is the typed carrier for a command's exit status. A message may be
// empty when the status alone carries the meaning (e.g. `run` mirroring a
// script's sys.exit(N)).
type exitError struct {
	code  int
	msg   string
	cause error
}

func (e *exitError) Error() string { return e.msg }

// Unwrap keeps errors.Is/errors.As working through the CLI's exit-code
// carrier, so callers can still identify typed causes such as a failed update
// verification.
func (e *exitError) Unwrap() error { return e.cause }

func exitf(code int, format string, args ...any) error {
	return &exitError{code: code, msg: fmt.Sprintf(format, args...)}
}

// exitCausef attaches a typed cause while mapping an error to an exit code.
func exitCausef(code int, cause error, format string, args ...any) error {
	return &exitError{code: code, msg: fmt.Sprintf(format, args...), cause: cause}
}

// usagef reports a bad invocation (missing prerequisite, invalid flag value).
func usagef(format string, args ...any) error { return exitf(2, format, args...) }

// sessionNotFoundError retains the session name while remaining compatible
// with errors.Is(err, state.ErrNotFound).
type sessionNotFoundError struct{ name string }

func (e *sessionNotFoundError) Error() string        { return fmt.Sprintf("session %q not found", e.name) }
func (e *sessionNotFoundError) Is(target error) bool { return target == state.ErrNotFound }

// sessionErr attaches the resolved name to a missing-session error.
func sessionErr(name string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, state.ErrNotFound) {
		return &sessionNotFoundError{name: name}
	}
	return err
}

// sessionLostError is the typed result of pruning a session after a terminal
// 401/404 (see pruneLost in helpers.go). It carries the session name so
// mapError can reproduce the exact pre-B-10 message
// ("[colab] Session '<name>' appears to be lost (404/401). Cleaning up.",
// exit 1) instead of pruneLost hand-rolling exitf. Its Error() returns that
// final message verbatim, so any surface that prints the error before
// mapping still shows the identical text.
type sessionLostError struct{ name string }

func (e *sessionLostError) Error() string {
	return fmt.Sprintf("[colab] Session '%s' appears to be lost (404/401). Cleaning up.", e.name)
}

// Is keeps errors.Is(err, runtime.ErrSessionLost) working through the prune,
// mirroring sessionNotFoundError above. mapError checks the concrete type
// before its ErrSessionLost case, so the name-carrying message wins.
func (e *sessionLostError) Is(target error) bool { return target == runtime.ErrSessionLost }

// mapError is the central error→message/exit-code table (docs/03 §5). It never
// string-matches a status code and always redacts free-form messages.
//
// B-10 inventory (2026-12-09): this table is the destination, not yet the
// whole story. Deliberate per-command overrides outside it, counted by grep
// over internal/cli/*.go excluding *_test.go and excluding this file:
//
//   - usage exit 2: usagef(...) ×109 and direct exitf(2, ...) ×11 (the
//     helpers.go arg validators noArgs/exactArgs/maxArgs plus pre-allocation
//     validation). Exit 2 is an invocation error, so it is decided where the
//     invalid flag/value is known, before any allocation; flagError below
//     does the same for cobra parse errors.
//   - direct exitf(1, "[colab] <cmd>: ...", logx.Redact(err)) reports ×86:
//     each carries a command-specific prefix the generic table cannot
//     reproduce. Because they already build an *exitError, the passthrough
//     above keeps their exact code and message.
//   - variable-code exitf(code|exitCode|rc|exit|ee.code, ...) ×10 plus
//     exitf(130, ...) ×2: script and remote exit-code mirroring (sys.exit,
//     audit-severity, ssh remote code, cancellation), where the code is data
//     from the kernel/process, not an error class.
//   - exitCausef(...) ×7: typed-cause sites whose cause callers still
//     errors.As through the exitError carrier.
//
// Migration is incremental: pruneLost (helpers.go) was the hand-rolled
// 404/401 site and now returns *sessionLostError, mapped below. Remaining
// sites are catalogued here so new commands route new error classes through
// this table instead of adding another override. Current mapError call
// sites (2026-12-09): root.go ×2 (deps construction in PersistentPreRunE,
// execute tail) and execution.go redactedExecError ×1.
func mapError(err error) error {
	if err == nil {
		return nil
	}
	var ee *exitError
	if errors.As(err, &ee) {
		return ee
	}
	var missing *sessionNotFoundError
	if errors.As(err, &missing) {
		return exitf(1, "[colab] Session '%s' not found.", missing.name)
	}
	var lost *sessionLostError
	if errors.As(err, &lost) {
		// Before the generic ErrSessionLost case below: the pruned-session
		// message carries the name and the cleanup note, and must produce
		// the identical text pruneLost emitted before B-10.
		return exitf(1, "%s", lost.Error())
	}
	switch {
	case errors.Is(err, colabapi.ErrTooManyAssignments):
		return exitf(1, "[colab] Allocation refused (precondition failed). This can mean "+
			"too many active sessions, or a temporary usage or capacity limit for "+
			"the requested runtime. Run `golab stop` to free up a session, wait "+
			"and retry, or try a different accelerator.")
	case errors.Is(err, colabapi.ErrNoQuota):
		return exitf(1, "[colab] %s", logx.Redact(err.Error()))
	case errors.Is(err, colabapi.ErrCapacity):
		// A stable reason code keeps this actionable in text and structured
		// output; both modes print this same message on stderr.
		return exitf(1, "[colab] %s: Colab has no spare capacity for the requested runtime. "+
			"Wait a few minutes and retry, or try a different runtime or accelerator. "+
			"Run `golab sessions` first if an allocation may have succeeded anyway.",
			colabapi.ReasonOf(err))
	case errors.Is(err, runtime.ErrSessionLost):
		return exitf(1, "[colab] Session appears to be lost (404/401). Run `golab sessions` to check its state.")
	case errors.Is(err, ErrNoPendingExecution):
		return exitf(1, "[colab] No pending execution to resume for this session. "+
			"Run `golab run -s NAME SCRIPT` first; recovery is only possible after a transport interruption.")
	case errors.Is(err, runtime.ErrOutputGap):
		// OutputGapError's own message carries the resume hint; keep ordering
		// ahead of ErrTimeout because its unwrapped cause may be a TimeoutError.
		return exitf(1, "[colab] %s", logx.Redact(err.Error()))
	case errors.Is(err, runtime.ErrTimeout):
		return exitf(1, "[colab] %s", logx.Redact(err.Error()))
	case errors.Is(err, auth.ErrADCUnavailable), errors.Is(err, auth.ErrADCMissingScope),
		errors.Is(err, auth.ErrADCTimeout), errors.Is(err, auth.ErrNoAuthCode),
		errors.Is(err, auth.ErrNoClientConfig), errors.Is(err, auth.ErrUnknownProvider):
		// Missing credentials are a missing prerequisite, not a usage error in
		// the flag sense; upstream exits 1. Keep the actionable advice intact.
		return exitf(1, "[colab] %s", logx.Redact(err.Error()))
	case errors.Is(err, context.Canceled):
		return exitf(130, "")
	case errors.Is(err, state.ErrCorrupt):
		return exitf(1, "[colab] Corrupt state file: %s", logx.Redact(err.Error()))
	default:
		return exitf(1, "[colab] %s", logx.Redact(err.Error()))
	}
}

// flagError marks cobra/pflag parse errors as usage errors (exit 2).
func flagError(err error) error {
	if err == nil {
		return nil
	}
	return &exitError{code: 2, msg: strings.TrimSpace(err.Error())}
}
