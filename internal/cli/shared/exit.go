package shared

import "fmt"

// ExitError is the typed carrier for a command's exit status. A message may be
// empty when the status alone carries the meaning (e.g. `run` mirroring a
// script's sys.exit(N)).
//
// The fields are exported deliberately: package cli aliases this type
// (`type exitError = shared.ExitError`) so its existing call sites are
// unchanged, and fields defined here would be unreachable from cli if they
// were unexported (they would not even be visible to field selectors in the
// cli package). cli code therefore reads ee.Code / ee.Msg; construct values
// only through Exitf, ExitCausef and Usagef so the fields stay consistent.
type ExitError struct {
	Code  int
	Msg   string
	Cause error
}

func (e *ExitError) Error() string { return e.Msg }

// Unwrap keeps errors.Is/errors.As working through the CLI's exit-code
// carrier, so callers can still identify typed causes such as a failed update
// verification.
func (e *ExitError) Unwrap() error { return e.Cause }

func Exitf(code int, format string, args ...any) error {
	return &ExitError{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// ExitCausef attaches a typed cause while mapping an error to an exit code.
func ExitCausef(code int, cause error, format string, args ...any) error {
	return &ExitError{Code: code, Msg: fmt.Sprintf(format, args...), Cause: cause}
}

// Usagef reports a bad invocation (missing prerequisite, invalid flag value).
func Usagef(format string, args ...any) error { return Exitf(2, format, args...) }
