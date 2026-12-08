package cli

import (
	"os"

	"github.com/spf13/cobra"

	"github.com/20Youssef10/golab/internal/trace"
)

// NewTraceCommand wraps any other golab command with the redacted wire
// recorder. It is deliberately a thin adapter: all redaction lives in
// internal/trace so a different front end cannot accidentally weaken it.
func NewTraceCommand() *cobra.Command {
	var output string
	var unsafe bool
	cmd := &cobra.Command{
		Use:         "trace -- <command> [args]",
		Annotations: map[string]string{noTTLEnforcementAnnotation: "true"},
		Short:       "Run a command and append a redacted wire trace to an NDJSON file",
		Long: "trace wraps a command with GOLAB_TRACE-style recording. Headers and " +
			"query values are never written; bodies are reduced to a shape and hash. " +
			"--unsafe-bodies is UNSAFE: it adds redacted JSON bodies and must be " +
			"reviewed before the file is shared.",
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return usagef("[colab] trace: expected a command after --")
			}
			if output == "" {
				output = os.Getenv(trace.EnvPath)
			}
			if output == "" {
				output = "wire.ndjson"
			}
			cfg := trace.Config{Path: output, UnsafeBodies: unsafe}
			rec, err := trace.New(cfg)
			if err != nil {
				return usagef("[colab] trace: %v", err)
			}
			// The inner execute() reuses this command's Deps (they travel
			// in the context and root's PersistentPreRunE honours injected
			// deps), so the recorder must be installed here for the wrapped
			// command's client to record. app.New's context-config recorder
			// only applies when no Deps were injected, which never happens
			// under `trace` because the outer root already installed them.
			d := depsOf(cmd)
			prevTrace := d.Trace
			d.Trace = rec
			// Restore the previous recorder so a reused Deps does not leak
			// this invocation's trace into later commands.
			defer func() { d.Trace = prevTrace }()
			ctx := trace.WithConfig(cmd.Context(), cfg)
			code := execute(ctx, args, cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr())
			// No FlushWS here: execute() already flushes the recorder on
			// the inner root's Deps before returning (root.go), and
			// FlushWS clears the counters, so a second flush here was
			// always a no-op.
			if code != 0 {
				return exitf(code, "")
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "Trace file (default: $GOLAB_TRACE or wire.ndjson)")
	cmd.Flags().BoolVar(&unsafe, "unsafe-bodies", false,
		"UNSAFE: include redacted JSON bodies (verify before sharing the trace)")
	// Stop flag parsing at the wrapped command name so its flags (e.g. a
	// subcommand's -o/--json) are forwarded verbatim instead of being
	// stolen by `trace` when no `--` separator is used. With `--` the
	// separator already ends flag parsing; SetInterspersed(false) covers
	// the bare `golab trace --output f <cmd> ...` form.
	cmd.Flags().SetInterspersed(false)
	return cmd
}

// RegisterTraceCommands adds `trace` to the root command tree.
func RegisterTraceCommands(root *cobra.Command) { root.AddCommand(NewTraceCommand()) }
