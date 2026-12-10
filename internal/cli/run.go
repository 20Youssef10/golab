package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/20Youssef10/golab/internal/agentout" // [tier5] run --json
	"github.com/20Youssef10/golab/internal/app"
	"github.com/20Youssef10/golab/internal/envlock" // TIER4: --lockfile probe type
	"github.com/20Youssef10/golab/internal/logx"    // [tier5] --secret redemption
	"github.com/20Youssef10/golab/internal/nb"
	"github.com/20Youssef10/golab/internal/runtime"
	"github.com/20Youssef10/golab/internal/state"
)

// extractInlineEnv mirrors upstream's `_extract_env_args_from_script_args`:
// --env after the script path is still a colab option, everything else is
// forwarded verbatim to the script's sys.argv.
func extractInlineEnv(args []string) ([]string, []string) {
	var forwarded, env []string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--env":
			if i+1 >= len(args) {
				env = append(env, "")
				i++
			} else {
				env = append(env, args[i+1])
				i++
			}
		case strings.HasPrefix(args[i], "--env="):
			env = append(env, strings.TrimPrefix(args[i], "--env="))
		default:
			forwarded = append(forwarded, args[i])
		}
	}
	return forwarded, env
}

func stripShebang(body string) string {
	if !strings.HasPrefix(body, "#!") {
		return body
	}
	if i := strings.IndexByte(body, '\n'); i >= 0 {
		return body[i+1:]
	}
	return ""
}

// buildScriptPayloadWithSecrets is the parity engine shared by plain --env
// and the Tier-5 --secret/--env-file injectors. Values are always emitted as
// pyRepr literals; the existing shebang/argv contract is unchanged. [tier5]
func buildScriptPayloadWithSecrets(script string, args []string, env []envVar, secrets []injectedSecret) (string, error) {
	body, err := os.ReadFile(script)
	if err != nil {
		return "", err
	}
	argv := make([]string, 0, len(args)+1)
	argv = append(argv, filepath.Base(script))
	argv = append(argv, args...)
	literals := make([]string, 0, len(argv))
	for _, a := range argv {
		literals = append(literals, pyRepr(a))
	}
	var b strings.Builder
	b.WriteString("import sys, warnings\n")
	fmt.Fprintf(&b, "sys.argv = [%s]\n", strings.Join(literals, ", "))
	b.WriteString("__name__ = '__main__'\n")
	b.WriteString("warnings.filterwarnings('ignore', message=\"To exit: use\")\n")
	if len(secrets) == 0 {
		b.WriteString(envPrelude(env)) // byte-exact legacy path
	} else {
		b.WriteString(injectedPrelude(env, secrets))
	}
	b.WriteString(stripShebang(string(body)))
	return b.String(), nil
}

func systemExitCode(value string) int {
	code, _, _ := parseSystemExit(value)
	return code
}

// exitCodeFromOutputs mirrors CPython's sys.exit conventions.
func exitCodeFromOutputs(outs []runtime.Output) int {
	code := 0
	for _, o := range outs {
		if o.OutputType != "error" {
			continue
		}
		if o.EName == "SystemExit" {
			if c := systemExitCode(o.EValue); c != 0 {
				code = c
			}
			continue
		}
		return 1
	}
	return code
}

// isTransportError reports errors that may leave a kernel execution still
// running without a live socket. teardown must be skipped for these so the
// session and its Pending handle survive for `colab resume`.
func isTransportError(err error) bool {
	return errors.Is(err, runtime.ErrOutputGap) ||
		errors.Is(err, runtime.ConnectionLost) ||
		errors.Is(err, runtime.ErrTimeout)
}

// writePending records a recovery handle before code is submitted. The code's
// hash is kept for identification only; no source is reconstructed on resume.
// A failed write is fatal: an unpersisted handle makes `colab resume` fail
// with ErrNoPendingExecution, so the caller must abort before submission.
func writePending(d *app.Deps, s *state.Session, k runtime.Kernel, msgID, code string) error {
	sum := sha256.Sum256([]byte(code))
	s.Pending = &state.PendingExecution{
		MsgID:      msgID,
		SessionID:  k.SessionID(),
		StartedAt:  time.Now().UTC(),
		CodeSHA256: hex.EncodeToString(sum[:]),
	}
	if err := storePut(d, *s); err != nil {
		s.Pending = nil // never leave an unpersisted handle looking live
		return fmt.Errorf("could not record pending execution before submission: %w", err)
	}
	return nil
}

func bumpPending(d *app.Deps, s *state.Session, delivered int) {
	if s.Pending == nil {
		return
	}
	s.Pending.Delivered = delivered
	reportStateWriteError(d, "pending", storePut(d, *s))
}

func clearPending(d *app.Deps, s *state.Session) {
	if s.Pending == nil {
		return
	}
	s.Pending = nil
	reportStateWriteError(d, "pending", storePut(d, *s))
}

// executeTracked wraps Execute with Pending bookkeeping: a handle is written
// before submission, cleared on terminal success, and kept (with the recovered
// count) on any failure.
func executeTracked(ctx context.Context, d *app.Deps, s *state.Session, k runtime.Kernel, code string, opts runtime.ExecOptions) (*runtime.Result, error) {
	msgID := uuid.NewString()
	opts.MsgID = msgID
	if err := writePending(d, s, k, msgID, code); err != nil {
		return nil, err // no cell is submitted without a durable recovery handle
	}
	res, err := k.Execute(ctx, code, opts)
	if err != nil {
		var gap *runtime.OutputGapError
		if errors.As(err, &gap) {
			if s.Pending != nil && gap.MsgID != "" {
				s.Pending.MsgID = gap.MsgID
			}
			bumpPending(d, s, len(gap.Recovered))
		}
		return nil, err
	}
	clearPending(d, s)
	return res, nil
}

// runErrorReason classifies a failed Execute. A transport interruption keeps
// the session (no prune) and prints the recovery hint; only ErrSessionLost is
// pruned, as before.
func runErrorReason(d *app.Deps, name string, err error) (string, error) {
	if errors.Is(err, runtime.ErrSessionLost) {
		return "run_failed", pruneLost(d, name, err)
	}
	if isTransportError(err) {
		fmt.Fprintf(d.Stderr, "[colab] Work may still be running. Recover with: golab resume -s %s\n", name)
		return "transport_interrupted", err
	}
	return "run_failed", err
}

// emitClientErrorRecord writes the synthetic error record for a client-side
// cell failure, mirroring `exec --json`: the failure never reached the
// kernel's outputs, so it is reported in the same per-cell record shape
// before the original error is returned (H-02).
func emitClientErrorRecord(cells *agentout.CellWriter, red *execRedactor, index int, cellID *string, err error) error {
	if cells == nil {
		return nil
	}
	rec := agentout.CellResult{
		CellIndex: index, CellID: cellID, Status: "error",
		Data: []agentout.DataItem{}, Images: []string{},
		Error: &agentout.CellError{
			EName:     clientErrorEname(err),
			EValue:    red.Redact(err.Error()),
			Traceback: "",
		},
	}
	return cells.Emit(rec)
}

// effectiveTeardownReason maps the reason recorded for a failed run to the
// reason the deferred teardown actually uses. An --enforce CU breach that
// surfaced as a transport interruption (timeout/connection lost after the
// monitor cancelled the context) is a teardown, not a resumable
// interruption: the allocated VM must be released (H-02).
func effectiveTeardownReason(reason string, enforcedBreach bool) string {
	if reason == "transport_interrupted" && enforcedBreach {
		return "run_failed"
	}
	return reason
}

func teardown(ctx context.Context, d *app.Deps, name string, s state.Session, reason string) {
	fmt.Fprintf(d.Stderr, "[colab] Stopping session '%s'...\n", name)
	if fresh, err := d.Store.Get(name); err == nil && fresh.KernelID != "" {
		if kernel, err := d.RuntimeFor(ctx, fresh); err == nil {
			_ = kernel.Shutdown(ctx)
			_ = kernel.Close()
		}
	}
	if client, err := d.ColabClient(ctx); err == nil {
		_ = client.UnassignRuntime(ctx, s.Endpoint, s.RuntimeName)
	}
	_ = d.Store.Delete(name)
	writeEvent(d, name, "session_terminated", map[string]any{"reason": reason})
	fmt.Fprintln(d.Stderr, "[colab] Session terminated.")
}

func runCommand() *cobra.Command {
	var name, gpu, tpu string
	var highMem, keep bool
	var mountDriveRequested bool
	var timeout float64
	var env []string
	// TIER4 additions: notebook params, lockfile verification, run provenance.
	var paramsFlag []string
	var paramsFileFlag, lockfile, bundleOut string
	var bundleFlag bool
	// Tier 1 item 4: in-run compute-unit ceiling (advisory unless --enforce).
	var maxCU float64
	var runEnforce bool
	// [tier5] parity with exec.
	var secretNames, envFiles []string
	var outputImage string
	var jsonOutput bool
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run a Python script on a fresh Colab VM, then release it",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return usagef("[colab] Missing SCRIPT argument.")
			}
			// Validate before PersistentPreRunE/app.New: a typo must never
			// reach the allocation path or even initialise credentials.
			info, err := os.Stat(args[0])
			if err != nil || info.IsDir() {
				return usagef("[colab] Script not found: %s", args[0])
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) (runErr error) {
			d := depsOf(cmd)
			if err := validateTimeout(timeout); err != nil {
				return err
			}
			script := args[0]
			forwarded, inlineEnv := extractInlineEnv(args[1:])
			envVars, err := parseEnvVars(append(append([]string(nil), env...), inlineEnv...))
			if err != nil {
				return err
			}
			// TIER4: resolve papermill params and the lockfile before any
			// allocation: a bad file must never cost a billable VM.
			params := append([]string(nil), paramsFlag...)
			paramsFile := paramsFileFlag
			if strings.HasSuffix(strings.ToLower(script), ".ipynb") {
				var inlineParams []string
				var inlineFile string
				forwarded, inlineParams, inlineFile = extractInlineParams(forwarded)
				params = append(params, inlineParams...)
				if inlineFile != "" {
					paramsFile = inlineFile
				}
			}
			var lock *envlock.Lockfile
			if lockfile != "" {
				raw, readErr := os.ReadFile(lockfile)
				if readErr != nil {
					return usagef("[colab] Lockfile '%s' not found.", filepath.Base(lockfile))
				}
				lock, err = envlock.Parse(raw)
				if err != nil {
					return usagef("[colab] Invalid lockfile: %s", err.Error())
				}
			}
			// [tier5] Resolve --secret/--env-file BEFORE any allocation: a bad
			// key, mode or missing file must exit 2 with zero billable work.
			var cliSecrets []injectedSecret
			var sensitive []logx.Secret
			for _, secretName := range secretNames {
				value, err := resolveSecretValue(cmd.Context(), secretName)
				if err != nil {
					return err
				}
				cliSecrets = append(cliSecrets, injectedSecret{name: secretName, value: value})
				sensitive = append(sensitive, value)
			}
			for _, envFile := range envFiles {
				vars, secrets, err := parseEnvFile(envFile)
				if err != nil {
					return err
				}
				envVars = append(envVars, vars...)
				for _, s := range secrets {
					sensitive = append(sensitive, s.value)
				}
			}
			red := newExecRedactor(sensitive...)
			// Redact every error surface, including errors set by the teardown
			// defer registered below (defers run LIFO, so this wrapper is last).
			defer func() {
				if runErr != nil {
					runErr = redactedExecError(runErr, red)
				}
			}()
			if err := validateSessionName(name); err != nil {
				return err
			}
			// Validate before allocating: a typo must not cost real compute.
			info, err := os.Stat(script)
			if err != nil || info.IsDir() {
				return usagef("[colab] Script not found: %s", script)
			}
			opts, err := resolveRuntimeOptions(gpu, tpu, highMem)
			if err != nil {
				return err
			}
			if name == "" {
				name = randomName("run-")
			}
			if highMem && highMemOnly(opts.accelerator) {
				fmt.Fprintln(d.Stderr, "[colab] --high-mem ignored: this accelerator only offers one machine shape.")
			}
			if explainRequested(cmd) {
				cleanup := "unassign"
				if keep {
					cleanup = "keep"
				}
				fmt.Fprintln(d.Stdout, ExplainPlan(cmd, PlanFields{
					Operation: "run", Method: "POST", API: apiLabel(d),
					Variant: string(opts.variant), Accelerator: string(opts.accelerator),
					Shape: opts.shape.String(), Session: name, Cleanup: cleanup,
					CreatesSession: true, Billable: true,
				}))
				return nil
			}
			// Issue #74 / PR #200: a notebook is parsed up front so a malformed
			// file never costs a VM allocation. readCodeBlocks (execution.go)
			// is the single notebook parser; markdown cells are dropped there.
			isNB := strings.HasSuffix(strings.ToLower(script), ".ipynb")
			var notebook *nb.Notebook
			var blocks []codeBlock
			var payload string
			if isNB {
				var err error
				blocks, notebook, err = readCodeBlocks(d, script)
				if err != nil {
					return err
				}
				// TIER4: inject -p/--params-file assignments after the
				// parameters-tagged cell, before any VM is allocated.
				blocks, err = applyNotebookParams(notebook, blocks, params, paramsFile)
				if err != nil {
					return err
				}
				if len(forwarded) > 0 {
					// No sys.argv injection for notebooks: never echo the values.
					fmt.Fprintf(d.Stderr, "[colab] Warning: extra arguments ignored for notebook '%s' (no sys.argv injection).\n", filepath.Base(script))
				}
			} else {
				// Read the plain script up front, next to the notebook parse
				// above: an unreadable file must fail before createSession so it
				// costs zero requests and never runs an empty (false-success)
				// payload on a billable VM. The Stat checks above only narrow
				// the TOCTOU/permission/special-file window.
				var err error
				payload, err = buildScriptPayloadWithSecrets(script, forwarded, envVars, cliSecrets)
				if err != nil {
					return usagef("[colab] Could not read script '%s': %v", script, err)
				}
			}
			if err := guardBudget(cmd.Context(), d, cmd); err != nil {
				return err
			}
			// H-02: when --max-cu is set, sample ccu-info BEFORE allocating
			// so an already-breached ceiling refuses (or warns) without
			// creating a billable VM just to discover the breach at t=0.
			if err := precheckRunCU(cmd.Context(), d, cmd, maxCU, runEnforce); err != nil {
				return err
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
			defer stop()

			fmt.Fprintf(d.Stderr, "[colab] Creating session '%s'...\n", name)
			s, err := createSession(ctx, d, name, opts)
			if err != nil {
				return mapAssignFailure(err, opts)
			}
			writeEvent(d, name, "session_created", map[string]any{"via": "run"})
			// Tier 1 item 4: start the bounded in-run CU monitor after the
			// billable runtime exists, so a breach can interrupt and stop it.
			monCtx, cuMon, cuErr := runCUMonitorStarter(ctx, d, cmd, maxCU, runEnforce)
			if cuErr != nil {
				// H-02: the billable runtime already exists; tear it down
				// instead of returning and orphaning it.
				if !keep {
					teardown(context.Background(), d, name, s, "run_failed")
				}
				return cuErr
			}
			if cuMon != nil {
				ctx = monCtx
				defer cuMon.Stop()
			}
			fmt.Fprintf(d.Stderr, "[colab] Session READY (%s). Executing %s...\n", name, script)

			// Opt-in creation-time mount, placed before this run attaches
			// its own kernel: mountDrive's runAutomation attaches and
			// closes its own handle first, so the two attaches never
			// overlap, and the mount precedes the /content prelude,
			// lockfile probe, user cells and --bundle recording — scripts
			// (and notebooks, and the bundle provenance check) already see
			// /content/drive. Failures warn only (redacted) and execution
			// continues. Detached runs never pass through this RunE: the
			// tier-3 wrapper calls runDetached instead, which mounts at
			// the equivalent point (after createSession, before the
			// launcher cell) in detach.go.
			if mountDriveRequested {
				if err := mountDrive(ctx, d, cmd, name, "/content/drive", true, true); err != nil {
					fmt.Fprintf(d.Stderr, "[colab] --mount-drive: %s\n", logx.Redact(err.Error()))
				}
			}

			kernel, err := d.RuntimeFor(ctx, &s)
			if err != nil {
				if !keep {
					// A CU-breach cancellation must still release the runtime:
					// cleanup runs on a detached context (already the case in
					// the deferred teardown below).
					teardown(context.Background(), d, name, s, "run_failed")
				}
				return pruneLost(d, name, err)
			}
			// [tier5] run --json uses the same per-cell record writer as exec.
			// /content setup cells are not recorded, only user cells.
			var cells *agentout.CellWriter
			if jsonOutput {
				cells, err = newJSONCellWriter(cmd, d)
				if err != nil {
					if !keep {
						teardown(context.Background(), d, name, s, "run_failed")
					}
					return mapAgentOutError(err)
				}
				defer func() { _ = cells.Close() }()
			}
			outputHook := execOutputHook(d, outputImage)
			exitCode := 0
			reason := "run_completed"
			// cellsStarted gates the deferred *_output.ipynb write (H-02):
			// it is set only after the prelude and lockfile succeed, i.e.
			// once cell 1 is about to run — mirroring exec, whose deferred
			// write is registered only after its prelude succeeds.
			cellsStarted := false
			defer func() {
				setRunning(d, &s, nil)
				_ = kernel.Close()
				if isNB && notebook != nil && cellsStarted {
					out := strings.TrimSuffix(script, filepath.Ext(script)) + "_output.ipynb"
					if err := saveNotebookResult(d, notebook, out); err != nil {
						if runErr == nil {
							// The outputs exist nowhere else: fail the command
							// rather than claim a notebook was saved.
							runErr = err
						} else if d.Log != nil {
							d.Log.Debug("notebook output save failed after command error", "error", err)
						}
					}
				}
				// A transport interruption may leave the kernel still working.
				// Keep the session and Pending for `colab resume`; only Close
				// the local socket (above), never Shutdown/Unassign/Delete.
				// Exception (H-02): an --enforce CU breach that surfaced as a
				// transport-style error is an enforced stop, not a resumable
				// interruption — the allocated VM is released.
				finalReason := effectiveTeardownReason(reason, cuMon != nil && cuMon.breached.Load())
				if finalReason == "transport_interrupted" {
					return
				}
				if !keep {
					teardown(context.Background(), d, name, s, finalReason)
				}
			}()

			if _, err := executeTracked(ctx, d, &s, kernel, contentPrelude, runtime.ExecOptions{IdleTimeout: 30 * time.Second, StoreHistory: runtime.StoreHistoryDisabled()}); err != nil {
				var e error
				reason, e = runErrorReason(d, name, err)
				return e
			}

			// TIER4: verify hardware/interpreter and install the lockfile on
			// the freshly allocated VM before the user's code runs.
			var probedEnv *envlock.Lockfile
			if lock != nil {
				var e error
				probedEnv, e = applyLockfile(ctx, d, &s, kernel, lock)
				if e != nil {
					reason = "run_failed"
					return e
				}
			}
			cellsStarted = true

			if isNB {
				// One kernel for every cell: state set by an earlier cell is
				// visible to later cells. --env/--secret/--env-file are
				// re-applied per cell (each Execute is independent). [tier5]
				prelude := injectedPrelude(envVars, cliSecrets)
			cells:
				for i, block := range blocks {
					code := prelude + string(block.code)
					// F-09: read the title from the user's cell only, as
					// exec does — the prelude may carry injected secrets
					// and must never become an ID persisted in state.
					label := nb.Title(block.code)
					if label == "" {
						label = block.id
					}
					var cellID *string
					suffix := ""
					if label != "" {
						cellID = &label
						suffix = " - " + label
					}
					fmt.Fprintf(d.Stderr, "[colab] Executing cell %d/%d%s...\n", i+1, len(blocks), suffix)
					setRunning(d, &s, running("run("+filepath.Base(script)+")"))
					setLastExecution(d, &s, script, cellID)
					var renderErr error
					cellOpts := runtime.ExecOptions{
						IdleTimeout: timeoutOption(timeout),
						OnOutput: func(o runtime.Output) {
							if jsonOutput {
								return // records are built from the returned outputs
							}
							if e := outputHook(red.Output(o)); e != nil && renderErr == nil {
								renderErr = e
							}
						},
					}
					// F-09 (run notebook): disable kernel history on the
					// combined cell when the injected prelude is present.
					// Splitting the prelude into its own cell per block
					// would add unrecorded executions between recorded
					// cells and break the per-cell record/pending
					// attribution below, so the combined-cell direction
					// is taken here as in exec.
					if prelude != "" {
						cellOpts.StoreHistory = runtime.StoreHistoryDisabled()
					}
					res, err := executeTracked(ctx, d, &s, kernel, code, cellOpts)
					if err == nil && renderErr != nil {
						err = renderErr
					}
					switch {
					case err != nil:
						// H-02: mirror exec --json — emit a synthetic error
						// record for the failed cell before failing.
						if jsonOutput {
							if e := emitClientErrorRecord(cells, red, i, cellID, err); e != nil {
								reason = "run_failed"
								return e
							}
						}
						var e error
						reason, e = runErrorReason(d, name, err)
						return e
					default:
						warnTruncated(d, res)
						if jsonOutput {
							rec, buildErr := buildCellRecord(res.Outputs, i, cellID, outputImage, red, d.Stderr)
							if buildErr != nil {
								reason = "run_failed"
								return buildErr
							}
							if e := cells.Emit(rec); e != nil {
								reason = "run_failed"
								return e
							}
						}
						safeOutputs := red.Outputs(res.Outputs)
						notebookCellResult(&notebook.Cells[block.cellIdx], safeOutputs, res.ExecutionCount)
						logExecution(d, name, red.Redact(code), safeOutputs, map[string]any{
							"via": "run", "cell_index": i, "cell_id": block.id,
						})
						if c := exitCodeFromOutputs(res.Outputs); c != 0 {
							exitCode = c
							reason = "run_failed"
							break cells // CPython-style: stop on the first failing cell
						}
					}
				}
			} else {
				// payload was built before createSession, so an unreadable
				// script could never reach the allocation path above.
				setRunning(d, &s, running("run("+filepath.Base(script)+")"))
				setLastExecution(d, &s, script, nil)
				var renderErr error
				scriptOpts := runtime.ExecOptions{
					IdleTimeout: timeoutOption(timeout),
					OnOutput: func(o runtime.Output) {
						if jsonOutput {
							return // records are built from the returned outputs
						}
						if e := outputHook(red.Output(o)); e != nil && renderErr == nil {
							renderErr = e
						}
					},
				}
				// F-09 (run script): the payload bundles argv/__name__/
				// warnings setup, the injected prelude (envPrelude or
				// injectedPrelude — both empty iff no values were
				// injected, see secrets.go injectedPrelude) and the script
				// body into one executeTracked unit whose pending handle
				// hashes the whole payload. Splitting the prelude out
				// would change that pending/resume unit and the synthetic
				// record's error attribution, so disable kernel history
				// on the combined payload cell instead.
				if injectedPrelude(envVars, cliSecrets) != "" {
					scriptOpts.StoreHistory = runtime.StoreHistoryDisabled()
				}
				res, err := executeTracked(ctx, d, &s, kernel, payload, scriptOpts)
				if err == nil && renderErr != nil {
					err = renderErr
				}
				switch {
				case err != nil:
					// H-02: mirror exec --json — emit a synthetic error
					// record for the failed cell before failing.
					if jsonOutput {
						if e := emitClientErrorRecord(cells, red, 0, nil, err); e != nil {
							reason = "run_failed"
							return e
						}
					}
					var e error
					reason, e = runErrorReason(d, name, err)
					return e
				default:
					warnTruncated(d, res)
					if jsonOutput {
						rec, buildErr := buildCellRecord(res.Outputs, 0, nil, outputImage, red, d.Stderr)
						if buildErr != nil {
							reason = "run_failed"
							return buildErr
						}
						if e := cells.Emit(rec); e != nil {
							reason = "run_failed"
							return e
						}
					}
					exitCode = exitCodeFromOutputs(res.Outputs)
					if exitCode != 0 {
						reason = "run_failed"
					}
					logExecution(d, name, red.Redact(payload), red.Outputs(res.Outputs), map[string]any{"via": "run"})
				}
			}
			// TIER4: record provenance only after a successful execution;
			// it stays "recorded", never a verified replay claim.
			if bundleFlag {
				codeBytes, readErr := os.ReadFile(script)
				if readErr != nil {
					reason = "run_failed"
					return readErr
				}
				out := bundleOut
				if out == "" {
					out = "run.json"
				}
				if err := recordRunBundle(cmd.Context(), d, &s, kernel, script, codeBytes, out, probedEnv); err != nil {
					reason = "run_failed"
					return err
				}
			}
			if ctx.Err() != nil {
				return exitf(130, "")
			}
			if exitCode != 0 {
				return exitf(exitCode, "")
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&name, "session", "s", "", "Ephemeral session name")
	cmd.Flags().BoolVar(&mountDriveRequested, "mount-drive", false, "Mount Google Drive at /content/drive before running (browser consent still required; failures only warn)")
	cmd.Flags().StringVar(&gpu, "gpu", "", "GPU accelerator variant")
	cmd.Flags().StringVar(&tpu, "tpu", "", "TPU accelerator variant")
	cmd.Flags().BoolVar(&highMem, "high-mem", false, "Request a high-RAM machine shape")
	cmd.Flags().BoolVar(&keep, "keep", false, "Do not stop the session after the script finishes")
	cmd.Flags().Float64Var(&timeout, "timeout", 30, "Seconds without output before failing (0 for no limit)")
	cmd.Flags().StringArrayVar(&env, "env", nil, "Set KEY=VALUE in the remote kernel (repeatable)")
	// TIER4 flags.
	cmd.Flags().StringArrayVarP(&paramsFlag, "param", "p", nil, "Set NAME=VALUE notebook parameter (repeatable)")
	cmd.Flags().StringVar(&paramsFileFlag, "params-file", "", "JSON/YAML notebook params file")
	cmd.Flags().StringVar(&lockfile, "lockfile", "", "Verify and install this environment lockfile before running")
	cmd.Flags().BoolVar(&bundleFlag, "bundle", false, "Record a provenance manifest for this run")
	cmd.Flags().StringVar(&bundleOut, "out", "", "Provenance manifest path for --bundle (default run.json)")
	// Tier 1 item 4 (surgical additions; keep this block together).
	cmd.Flags().Float64Var(&maxCU, "max-cu", 0, "Minimum compute-unit balance to maintain during the run (0 disables)")
	cmd.Flags().BoolVar(&runEnforce, "enforce", false, "Interrupt and stop the run when --max-cu is breached")
	// [tier5] run/exec parity: same helpers, same record contract.
	cmd.Flags().StringArrayVar(&secretNames, "secret", nil, "Inject NAME from the process environment or OS keyring into the kernel (repeatable)")
	cmd.Flags().StringArrayVar(&envFiles, "env-file", nil, "Load KEY=VALUE from a mode-0600 file into the kernel (repeatable)")
	cmd.Flags().StringVar(&outputImage, "output-image", "", "Path to save a displayed image")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Print one JSON record per executed cell on stdout")
	// Unknown options after SCRIPT belong to the script, not to golab.
	cmd.Flags().SetInterspersed(false)
	return cmd
}

func registerRunCommands(root *cobra.Command) { root.AddCommand(runCommand()) }
