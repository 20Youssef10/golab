package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/20Youssef10/golab/internal/agentout"
	"github.com/20Youssef10/golab/internal/app"
	"github.com/20Youssef10/golab/internal/auth"
	"github.com/20Youssef10/golab/internal/cli/shared"
	"github.com/20Youssef10/golab/internal/platform"
	"github.com/20Youssef10/golab/internal/state"
	"github.com/20Youssef10/golab/internal/update"
)

type outputWriterKey struct{}
type outputFormatKey struct{}
type updateJoinKey struct{}

// WithDeps injects a pre-built dependency graph. It is intended for tests and
// for embedding golab's CLI inside another program. The deps context key and
// accessors live in the shared leaf (internal/cli/shared, B-12 step 2) — one
// key, moved not duplicated — and these wrappers keep cli call sites unchanged.
func WithDeps(ctx context.Context, d *app.Deps) context.Context {
	return shared.WithDeps(ctx, d)
}

func depsFromContext(ctx context.Context) (*app.Deps, bool) {
	return shared.DepsFromContext(ctx)
}

// depsOf is called from RunE only after PersistentPreRunE has installed deps.
func depsOf(cmd *cobra.Command) *app.Deps {
	return shared.DepsOf(cmd)
}

func nowUTC() time.Time { return time.Now().UTC() }

// Test seams. Production uses the real constructors; tests swap them so the
// auto-update notice's network traffic and dependency construction stay local.
var newAppDeps = app.New
var maybeCheckFn = update.MaybeCheck

// Termination-signal seams (B-03). Production registers a real os/signal
// channel; tests swap these to capture the channel and feed fake signals, so
// no test needs to send a real signal to its own process.
var notifyTerminationSignals = func(ch chan<- os.Signal) {
	signal.Notify(ch, terminationSignals...)
}
var stopTerminationSignals = signal.Stop

type rootOptions struct {
	clientOAuthConfig string
	config            string
	logToStderr       bool
	authProvider      string
	scopes            string
	publicAPI         bool
	noPublicAPI       bool
	debug             bool
	outputFormat      string
	explain           bool
	assumeYes         bool
	budgetProfile     string
	account           string
}

// NewRootCommand builds the command tree with the global flags of upstream's
// cli.py callback. All I/O goes through the supplied writers.
func NewRootCommand(in io.Reader, out, errOut io.Writer) *cobra.Command {
	opts := &rootOptions{
		clientOAuthConfig: defaultOAuthConfigPath(),
		authProvider:      envOr("COLAB_AUTH", string(auth.DefaultAuthProvider)),
		scopes:            envOr("COLAB_SCOPES", string(auth.DefaultScopeMode)),
		publicAPI:         parseBoolEnv(os.Getenv("COLAB_CLI_PUBLIC_API")),
		debug:             parseBoolEnv(os.Getenv("COLAB_DEBUG")),
		outputFormat:      envOr("COLAB_OUTPUT", "text"),
		assumeYes:         parseBoolEnv(os.Getenv("COLAB_ASSUME_YES")),
		budgetProfile:     envOr("GOLAB_BUDGET_PROFILE", "default"),
		account:           envOr(app.AccountEnvVar, ""),
	}
	root := &cobra.Command{
		Use:           "golab",
		Short:         "Colab CLI",
		Long:          "golab — unofficial Go implementation of the Google Colab CLI",
		SilenceErrors: true,
		SilenceUsage:  true,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			// CLI-02: normalise the format ONCE, up front. Every later check
			// (prompt redirect, pass-through, the format stamped on the
			// context, the agentout writer) must agree; the prompt redirect
			// used to compare case-sensitively while the writer did not, so
			// `--output JSON` leaked the OAuth code prompt into the document.
			opts.outputFormat = normalizeOutputFormat(opts.outputFormat)
			// Validate the scope mode even with injected deps so a bad --scopes
			// value is always a flag error, never a silent fallback to full.
			scopeMode, err := auth.ParseScopeMode(opts.scopes)
			if err != nil {
				return flagError(err)
			}
			d, injected := depsFromContext(cmd.Context())
			if !injected {
				provider, err := auth.ParseAuthProvider(opts.authProvider)
				if err != nil {
					return flagError(err)
				}
				usePublic := resolvePublicAPI(cmd, opts)
				cfg := app.Config{
					ClientOAuthConfigPath: opts.clientOAuthConfig,
					SessionsFile:          opts.config,
					LogToStderr:           opts.logToStderr,
					Debug:                 opts.debug,
					AuthProvider:          provider,
					// P2-1 completion: only a flag actually changed on this
					// command line outranks the stored profile. The env-seeded
					// defaults in opts must not — they are the fallback the
					// profile resolution in app.New/factories consults last.
					AuthProviderExplicit: flagChanged(cmd, "auth"),
					Scopes:               scopeMode,
					ScopesExplicit:       flagChanged(cmd, "scopes"),
					UsePublicAPI:         &usePublic,
					Account:              opts.account,
				}
				// In structured mode stdout is a machine-readable stream. The
				// interactive OAuth code prompt must go to stderr or it
				// corrupts the document before the first event is emitted.
				if opts.outputFormat == "json" || opts.outputFormat == "ndjson" {
					cfg.PromptWriter = cmd.ErrOrStderr()
				}
				d, err = newAppDeps(cmd.Context(), cfg)
				if err != nil {
					return mapError(err)
				}
			}
			// Cobra's writers win so help output and command output share the
			// same streams, including in golden tests. In structured mode,
			// stdout is wrapped in the agent-safe event writer; diagnostics
			// stay on stderr.
			//
			// Pass-through: a subcommand that itself emits a JSON document
			// via --json (budget, ps, reap, audit, doctor, …) must not have
			// that document wrapped as the "text" of a golab/1 event —
			// JSON-in-string double-encoding forces every consumer to
			// unquote before it can parse. Under --output json such a
			// command writes to the raw stdout instead; its document is
			// already the structured output. The pass-through is limited
			// to the "json" format: under "ndjson" the agentout framing is
			// the contract (exec/run --json cell records are forwarded as
			// typed events for the MCP runner), so it stays unchanged.
			var outWriter io.Writer
			if opts.outputFormat == "json" && subcommandJSONRequested(cmd) {
				outWriter = cmd.OutOrStdout()
			} else {
				outWriter, err = agentout.NewWriter(cmd.OutOrStdout(), opts.outputFormat)
				if err != nil {
					return flagError(err)
				}
			}
			d.SetStreams(cmd.InOrStdin(), outWriter, cmd.ErrOrStderr())
			ctx := shared.WithDeps(cmd.Context(), d)
			// Record the requested format even on the pass-through path
			// below: with raw stdout the writer alone no longer says
			// whether --output json was asked for, and exec/run --json
			// need it to choose a single cells document over NDJSON lines.
			ctx = context.WithValue(ctx, outputFormatKey{}, opts.outputFormat)
			if outWriter != cmd.OutOrStdout() {
				ctx = context.WithValue(ctx, outputWriterKey{}, outWriter)
			}
			// Start the throttled notice only after the command's writers are
			// installed, so its callback never sees a half-configured Deps.
			// Its join handle travels on the context: execute() waits on it
			// before returning so no banner can outlive the command.
			if !injected {
				if join := autoUpdateNotice(ctx, d, cmd); join != nil {
					ctx = context.WithValue(ctx, updateJoinKey{}, join)
				}
			}
			// RunE handlers read the dependency graph from the command context.
			// Without this, a real (non-injected) invocation panics. Store it on
			// the root too so execute() can finalise the structured writer.
			cmd.SetContext(ctx)
			cmd.Root().SetContext(ctx)
			// Tier 1 item 2: local-only session-expiry check on every
			// invocation, except --explain (a no-network dry run) and the
			// suppressed read-only diagnostics: those must never mutate state
			// or stop an expired session before inspecting it (e.g. doctor
			// --fix must still see the insecure mode it is meant to remediate).
			if !explainRequested(cmd) && !suppressed(cmd) {
				checkExpiredSessions(ctx, d)
			}
			return nil
		},
	}
	// We provide our own `help` command (docs/05); hide cobra's built-in one
	// so `golab --help` does not list it twice.
	root.SetHelpCommand(&cobra.Command{Hidden: true})
	root.SetIn(in)
	root.SetOut(out)
	root.SetErr(errOut)
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return flagError(err) })

	pf := root.PersistentFlags()
	pf.StringVarP(&opts.clientOAuthConfig, "client-oauth-config", "c", opts.clientOAuthConfig,
		"Path to client OAuth config JSON file")
	pf.StringVar(&opts.config, "config", "", "Path to session state file")
	pf.BoolVar(&opts.logToStderr, "logtostderr", false, "Log all output to stderr")
	pf.StringVar(&opts.authProvider, "auth", opts.authProvider,
		"Authentication strategy: oauth2 or adc")
	pf.StringVar(&opts.scopes, "scopes", opts.scopes,
		"OAuth scope set: full (default) or minimal (minimal cannot mount Drive)")
	pf.BoolVar(&opts.publicAPI, "public-api", opts.publicAPI,
		"Use the Colab Public API instead of the legacy tunnel API")
	pf.BoolVar(&opts.noPublicAPI, "no-public-api", !opts.publicAPI,
		"Use the legacy Colab tunnel API instead of the Public API")
	pf.StringVar(&opts.outputFormat, "output", opts.outputFormat,
		"Program output format: text, json or ndjson (diagnostics stay on stderr)")
	pf.BoolVar(&opts.explain, "explain", false,
		"Print a redacted dry-run plan for billable commands and exit")
	pf.BoolVar(&opts.assumeYes, "yes", opts.assumeYes,
		"Assume yes for non-destructive confirmations (never bypasses budget enforcement)")
	pf.StringVar(&opts.budgetProfile, "budget-profile", opts.budgetProfile,
		"Named golab.yaml budget profile for the guard (default: default; env GOLAB_BUDGET_PROFILE)")
	pf.StringVar(&opts.account, "account", opts.account,
		"Use a named account for this invocation (env GOLAB_ACCOUNT)")
	// Debug logging is enabled through COLAB_DEBUG (or --logtostderr); there is
	// deliberately no --debug flag in the upstream CLI surface.

	registerCommands(root)
	return root
}

// subcommandJSONRequested reports whether the invoked command carries a
// boolean --json flag that the user switched on. Only a real bool flag
// qualifies: a string --json (none exist today) must not disable framing.
// requestedOutputFormat reports the --output value for this invocation:
// the context value stamped by PersistentPreRunE, falling back to the
// inherited persistent flag (direct command construction in tests).
func requestedOutputFormat(cmd *cobra.Command) string {
	if cmd != nil {
		if v, ok := cmd.Context().Value(outputFormatKey{}).(string); ok && v != "" {
			return v
		}
		if f := cmd.InheritedFlags().Lookup("output"); f != nil {
			return strings.ToLower(strings.TrimSpace(f.Value.String()))
		}
		if cmd.Root() != nil {
			if f := cmd.Root().PersistentFlags().Lookup("output"); f != nil && f.Changed {
				return strings.ToLower(strings.TrimSpace(f.Value.String()))
			}
		}
	}
	return ""
}

func subcommandJSONRequested(cmd *cobra.Command) bool {
	if cmd == nil {
		return false
	}
	f := cmd.Flags().Lookup("json")
	if f == nil || f.Value.Type() != "bool" {
		return false
	}
	v, err := cmd.Flags().GetBool("json")
	return err == nil && v
}

// Execute runs the root command with the process's standard streams and maps
// errors to the exit-code contract (docs/01 §7).
func Execute(ctx context.Context, args []string) int {
	return executeWithArgv0(ctx, "", args, os.Stdin, os.Stdout, os.Stderr)
}

// terminationSignals are the signals that cancel a whole CLI invocation
// (B-03): the first asks the command to unwind, a second force-exits.
// Effectively-constant lookup table.
var terminationSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}

// signalContext derives a context cancelled by the first termination signal,
// installed once at the execute() root (the funnel behind Execute and
// ExecuteWithArgv0) so every command's ctx is signal-cancellable — Ctrl-C
// during `new`, ssh auto-create or detach allocation can then unwind instead
// of instantly killing the process and orphaning a billable VM with no local
// record. A second termination signal force-exits with 130: the first has
// already asked the command to clean up, so a second press is an explicit
// refusal to wait. The returned stop unregisters the signal channel and
// joins the watcher goroutine; it is idempotent.
//
// `run` and `resume` additionally wrap their command ctx in their own
// signal.NotifyContext; the registrations nest harmlessly (both channels
// receive each signal, and each stop only unregisters its own).
func signalContext(parent context.Context) (context.Context, func()) {
	sigCh := make(chan os.Signal, 2)
	notifyTerminationSignals(sigCh)
	ctx, stopWatch := watchTerminationSignals(parent, sigCh, func() { os.Exit(130) })
	var once sync.Once
	return ctx, func() {
		once.Do(func() {
			stopTerminationSignals(sigCh)
			stopWatch()
		})
	}
}

// watchTerminationSignals is signalContext's core over an injected signal
// source: the first signal received cancels the derived context, a second
// invokes onSecondSignal. A single channel drives both steps because a
// literal signal.NotifyContext can only cancel — it cannot count to a
// second signal. stop closes the watcher (joined before stop returns) and
// cancels the context; it is idempotent.
func watchTerminationSignals(parent context.Context, sigs <-chan os.Signal, onSecondSignal func()) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	stopCh := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		select {
		case <-sigs:
			cancel()
			select {
			case <-sigs:
				onSecondSignal()
			case <-stopCh:
			}
		case <-stopCh:
		}
	}()
	var once sync.Once
	return ctx, func() {
		once.Do(func() {
			close(stopCh)
			cancel()
			<-done
		})
	}
}

func execute(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) int {
	// B-03: one signal-derived context for the whole invocation (see
	// signalContext). Nested per-command NotifyContext installs in
	// run/resume compose harmlessly underneath it.
	ctx, stopSignals := signalContext(ctx)
	defer stopSignals()
	root := NewRootCommand(in, out, errOut)
	root.SetArgs(args)
	err := root.ExecuteContext(ctx)
	// tier6 hunk: emit any accumulated WebSocket frame summary so a redacted
	// wire trace is complete when the command returns.
	if d, ok := depsFromContext(root.Context()); ok && d != nil && d.Trace != nil {
		_ = d.Trace.FlushWS()
	}
	// The notice runs asynchronously; join it before returning so its stderr
	// write completes while the command's writers are still alive.
	if join, ok := root.Context().Value(updateJoinKey{}).(func()); ok && join != nil {
		join()
	}
	if w, ok := root.Context().Value(outputWriterKey{}).(io.Writer); ok {
		if closeErr := agentout.Close(w); closeErr != nil && err == nil {
			err = closeErr
		}
	}
	if err == nil {
		return 0
	}
	mapped := mapError(err)
	var ee *exitError
	if !asExitError(mapped, &ee) {
		fmt.Fprintln(errOut, mapped)
		return 1
	}
	if ee.Msg != "" {
		fmt.Fprintln(errOut, ee.Msg)
	}
	return ee.Code
}

func asExitError(err error, target **exitError) bool {
	return errors.As(err, target)
}

// autoUpdateNotice runs upstream's throttled release check off the critical
// path. It never writes to stdout and is skipped for injected test deps so a
// golden test can never make a network call. A --explain plan performs no
// billable work, so it must not make a network call either.
//
// The returned function joins the background check; nil means no asynchronous
// work was started.
func autoUpdateNotice(ctx context.Context, d *app.Deps, cmd *cobra.Command) func() {
	if explainRequested(cmd) {
		return nil
	}
	invoked := ""
	if cmd != nil {
		invoked = cmd.Name()
	}
	// A piped `ssh` (ProxyCommand or `-- CMD`) must keep stdout byte-exact and
	// must not pay for an unrelated network check.
	if suppressed(cmd) || (invoked == "ssh" && !platform.IsStdoutTTY()) || d.SettingsStore == nil {
		return nil
	}
	cfg, err := d.UpdateConfig(ctx)
	if err != nil || !cfg.Enabled {
		return nil
	}
	// Capture the writer before launching the goroutine so a later SetStreams
	// can never race with the callback's read of d.Stderr.
	stderr := d.Stderr
	return maybeCheckFn(ctx, cfg, func(rel *update.Release) {
		fmt.Fprintf(stderr, "[colab] Update available: %s. Run 'golab update --install' to upgrade.\n", rel.Version)
		// P3-1: atomic read-modify-write inside Update; failures stay
		// silent exactly as the former Load/Save sequence.
		_ = d.SettingsStore.Update(func(s *state.Settings) {
			now := time.Now()
			s.LastCheck = &now
			s.LatestVersion = rel.Version
		})
	})
}

// noTTLEnforcementAnnotation marks commands that must never trigger the
// root-level session-expiry enforcement. It is command metadata rather than a
// hand-maintained name list: the annotation lives next to the command and is
// visible to anyone reading its constructor. The constant and predicate live
// in the shared leaf (internal/cli/shared, B-12 step 1); these aliases keep
// cli call sites unchanged and the string single-sourced.
const noTTLEnforcementAnnotation = shared.NoTTLEnforcementAnnotation

func suppressed(cmd *cobra.Command) bool {
	return shared.Suppressed(cmd)
}

// flagChanged reports whether a persistent flag was explicitly set on this
// invocation's command line (as opposed to carrying its env-seeded or
// compiled default). It checks the invoked command's merged/inherited flag
// sets and, as a last resort, the root's persistent set.
func flagChanged(cmd *cobra.Command, name string) bool {
	if cmd == nil {
		return false
	}
	if f := cmd.Flags().Lookup(name); f != nil && f.Changed {
		return true
	}
	if f := cmd.InheritedFlags().Lookup(name); f != nil && f.Changed {
		return true
	}
	if root := cmd.Root(); root != nil {
		if f := root.PersistentFlags().Lookup(name); f != nil && f.Changed {
			return true
		}
	}
	return false
}

// normalizeOutputFormat canonicalises --output / COLAB_OUTPUT: trimmed and
// lower-cased, with the empty string meaning the default text format.
func normalizeOutputFormat(format string) string {
	f := strings.ToLower(strings.TrimSpace(format))
	if f == "" {
		return "text"
	}
	return f
}

// resolvePublicAPI honours an explicit flag over the COLAB_CLI_PUBLIC_API
// environment default. --no-public-api and --public-api are separate pflag
// variables so binding one never overwrites the other's default.
//
// CLI-01: the PARSED value of a changed flag wins. The former logic treated
// "flag present" as "flag true", so `--public-api=false` enabled the Public
// API and `--no-public-api=false` disabled it — the opposite of the request.
// When both are given pflag cannot say which came last, so the conservative
// opt-out switch (--no-public-api) wins.
func resolvePublicAPI(cmd *cobra.Command, opts *rootOptions) bool {
	usePublic := opts.publicAPI
	if cmd.Flags().Changed("no-public-api") {
		if v, err := cmd.Flags().GetBool("no-public-api"); err == nil {
			usePublic = !v
		} else {
			usePublic = false
		}
	}
	if cmd.Flags().Changed("public-api") && !cmd.Flags().Changed("no-public-api") {
		if v, err := cmd.Flags().GetBool("public-api"); err == nil {
			usePublic = v
		} else {
			usePublic = true
		}
	}
	return usePublic
}

func defaultOAuthConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".colab-cli-oauth-config.json"
	}
	return home + string(os.PathSeparator) + ".colab-cli-oauth-config.json"
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func parseBoolEnv(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// validateSessionName rejects invalid -s values before any network call.
func validateSessionName(name string) error {
	if name == "" {
		return nil
	}
	if err := state.ValidateName(name); err != nil {
		return usagef("[colab] %v", err)
	}
	return nil
}
