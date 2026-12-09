// Package shared is the leaf package for CLI command families extracted
// from internal/cli (B-12 steps 1-3, 2026-12-09). It imports only cobra,
// app and the standard library, so a family subpackage under
// internal/cli/<family>cmd can import it without an import cycle through
// package cli (which imports the family subpackages via register.go).
//
// Everything here has exactly one definition, in this package: the
// no-TTL-enforcement annotation and its predicate, the argument
// validators, the exit-error primitives and the deps context key.
// Package cli keeps thin aliases of these names so its existing call
// sites compile unchanged; do not re-define any of them in cli or in a
// family subpackage.
package shared

import "github.com/spf13/cobra"

// NoTTLEnforcementAnnotation marks commands that must never trigger the
// root-level session-expiry enforcement. It is command metadata rather than a
// hand-maintained name list: the annotation lives next to the command and is
// visible to anyone reading its constructor.
const NoTTLEnforcementAnnotation = "golab:no-ttl-enforcement"

// Suppressed reports whether cmd carries the no-TTL-enforcement annotation.
func Suppressed(cmd *cobra.Command) bool {
	return cmd != nil && cmd.Annotations[NoTTLEnforcementAnnotation] == "true"
}

// Argument validators that map misuse to exit code 2 (cobra's own validators
// would otherwise be mapped to the generic exit code 1).
func NoArgs(_ *cobra.Command, args []string) error {
	if len(args) != 0 {
		return Usagef("[colab] Unexpected argument %q.", args[0])
	}
	return nil
}

func ExactArgs(n int) cobra.PositionalArgs {
	return func(_ *cobra.Command, args []string) error {
		if len(args) != n {
			return Usagef("[colab] Expected %d argument(s), got %d.", n, len(args))
		}
		return nil
	}
}

func MaxArgs(n int) cobra.PositionalArgs {
	return func(_ *cobra.Command, args []string) error {
		if len(args) > n {
			return Usagef("[colab] Expected at most %d argument(s), got %d.", n, len(args))
		}
		return nil
	}
}
