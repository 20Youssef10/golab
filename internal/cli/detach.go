package cli

// TIER 3 ADDITION (detached runs). This file is new; it wraps the existing
// `run` command with --detach/--ttl and adds `jobs` and `logs`. It deliberately
// does not edit run.go. ADR-001 records the decision and the no-daemon non-goal.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/20Youssef10/golab/internal/app"
	"github.com/20Youssef10/golab/internal/contents"
	"github.com/20Youssef10/golab/internal/detach"
	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/runtime"
	"github.com/20Youssef10/golab/internal/state"
)

// Test seams with production defaults. Tests override these so run ids are
// deterministic and any local process launch is loud. Detached runs must never
// start a process locally: the child is started on the VM by the launcher cell.
var (
	detachNewID            = detach.NewID
	detachLocalLaunchGuard = func(spawnedLocal bool) {}
	detachNow              = func() time.Time { return time.Now().UTC() }
)

// runDetached implements `golab run --detach --ttl D SCRIPT`. Allocation and
// validation mirror `run`; the difference is that we submit ONE launcher cell,
// write a local manifest and keep the VM allocated. No local process, socket or
// daemon survives this function (ADR-001 non-goal: no local keep-alive).
func runDetached(cmd *cobra.Command, args []string, ttl time.Duration) error {
	d := depsOf(cmd)
	if ttl <= 0 {
		return usagef("[colab] run --detach requires --ttl DURATION (>0) so a forgotten job cannot bill forever (see ADR-001).")
	}
	// Invariant hook: a detached run NEVER spawns a local process. The child is
	// created on the VM by the launcher cell with start_new_session=True. Tests
	// replace this hook and fail if spawnedLocal is ever true.
	detachLocalLaunchGuard(false)

	script := args[0]
	// A notebook is not a plain Python script; embedding its JSON as source
	// would run nothing useful on the VM. Refuse it before any allocation.
	if strings.HasSuffix(strings.ToLower(script), ".ipynb") {
		return usagef("[colab] run --detach supports Python scripts only; use 'golab run' for notebooks.")
	}
	forwarded, inlineEnv := extractInlineEnv(args[1:])
	// Match the foreground path's precedence: --env flags first, then inline
	// KEY=VALUE positionals, so the last assignment wins identically in both
	// modes (previously detached runs inverted the order).
	envVars, err := parseEnvVars(append(append([]string(nil), inlineEnvFromFlags(cmd)...), inlineEnv...))
	if err != nil {
		return err
	}
	name, _ := cmd.Flags().GetString("session")
	gpu, _ := cmd.Flags().GetString("gpu")
	tpu, _ := cmd.Flags().GetString("tpu")
	highMem, _ := cmd.Flags().GetBool("high-mem")
	if err := validateSessionName(name); err != nil {
		return err
	}
	info, err := os.Stat(script)
	if err != nil || info.IsDir() {
		return usagef("[colab] Script not found: %s", script)
	}
	opts, err := resolveRuntimeOptions(gpu, tpu, highMem)
	if err != nil {
		return err
	}
	if name == "" {
		name = randomName("detach-")
	}
	// Read the script up front: an unreadable file must never reach allocation.
	body, err := os.ReadFile(script)
	if err != nil {
		return usagef("[colab] Could not read script '%s': %v", script, err)
	}
	id := detachNewID()
	if !detach.ValidID(id) {
		return fmt.Errorf("detach: generated unsafe run id %q", id)
	}
	if explainRequested(cmd) {
		fmt.Fprintln(d.Stdout, ExplainPlan(cmd, PlanFields{
			Operation: "run-detach", Method: "POST", API: apiLabel(d),
			Variant: string(opts.variant), Accelerator: string(opts.accelerator),
			Shape: opts.shape.String(), Session: name, Cleanup: "keep",
			CreatesSession: true, Billable: true,
		}))
		return nil
	}
	if err := guardBudget(cmd.Context(), d, cmd); err != nil {
		return err
	}

	started := detachNow()
	rec := detach.Record{
		ID: id, Session: name, Script: script, StartedAt: started, TTL: ttlString(ttl),
		// Fixed at submission: the remote watchdog enforces this absolute
		// deadline without any local timer or daemon (ADR-001).
		DeadlineAt: started.Add(ttl).UTC(),
	}
	launcher, err := detach.BuildLauncher(rec, body, forwarded, envMap(envVars))
	if err != nil {
		return err
	}

	fmt.Fprintf(d.Stderr, "[colab] Creating detached session '%s' (ttl=%s)...\n", name, ttl)
	ctx, stop := context.WithCancel(cmd.Context())
	defer stop()
	s, err := createSession(ctx, d, name, opts)
	if err != nil {
		return mapAssignFailure(err, opts)
	}
	// --mount-drive: honour it on the detach path too, mounted after
	// creation and BEFORE the launcher cell starts the detached child, so
	// the job sees /content/drive. mountDrive attaches and closes its own
	// kernel handle first, so attach never overlaps the launcher attach
	// below. Failure only warns (redacted); the job was asked for and
	// still launches, mirroring foreground run.
	if f := cmd.Flags().Lookup("mount-drive"); f != nil && f.Changed {
		if v, verr := cmd.Flags().GetBool("mount-drive"); verr == nil && v {
			if err := mountDrive(ctx, d, cmd, name, "/content/drive", true, true); err != nil {
				fmt.Fprintf(d.Stderr, "[colab] --mount-drive: %s\n", logx.Redact(err.Error()))
			}
		}
	}
	kernel, err := d.RuntimeFor(ctx, &s)
	if err != nil {
		teardown(context.Background(), d, name, s, "detach_failed")
		return pruneLost(d, name, err)
	}
	// The launcher cell is short-lived: it starts the detached remote child and
	// returns. We DO wait for this cell (not the child) so a submission failure
	// is surfaced, then close the local socket. The VM stays allocated.
	// F-09: the VM-side runner deletes payload.b64 itself right after reading
	// it (the watchdog's deadline is an embedded number, so no second reader
	// races the unlink); the --env values then live only in the runner
	// process environment for the run's lifetime, on the user's own VM.
	_, err = kernel.Execute(ctx, launcher, runtime.ExecOptions{IdleTimeout: 30 * time.Second, StoreHistory: runtime.StoreHistoryDisabled()})
	closeErr := kernel.Close()
	if err != nil || closeErr != nil {
		teardown(context.Background(), d, name, s, "detach_failed")
		if err != nil {
			return err
		}
		return closeErr
	}

	// Write the local manifest AFTER the cell is accepted: a failed submission
	// must not leave a run id that points at nothing.
	if err := saveDetachRecord(d, rec); err != nil {
		// BUG-07: the launcher already started work on an allocated VM. If
		// the local record cannot be persisted, `jobs`/`logs` could never
		// find that VM again — tear it down instead of orphaning a billable
		// runtime, and fail loudly.
		teardown(context.Background(), d, name, s, "detach_failed")
		// P3-11: no literal "[colab] " prefix here — mapError's generic
		// case adds it, and a literal prefix double-prints.
		return fmt.Errorf("detached run %s started on session '%s' but recording it locally failed: %w; torn down the session to avoid an orphaned billable VM", id, name, err)
	}
	writeEvent(d, name, "detached_run_started", map[string]any{
		"run_id": id, "ttl": rec.TTL, "deadline": rec.DeadlineAt.Format(time.RFC3339),
	})
	fmt.Fprintf(d.Stdout, "%s\n", id)
	fmt.Fprintf(d.Stderr, "[colab] Detached run %s started. VM '%s' stays allocated until you stop it; deadline=%s enforced by a remote watchdog (VM must stay alive; see ADR-001).\n", id, name, rec.DeadlineAt.Format(time.RFC3339))
	fmt.Fprintf(d.Stderr, "[colab] Follow with: golab logs %s -f   |   golab jobs\n", id)
	return nil
}

// inlineEnvFromFlags reads --env entries declared on `run`. It is separate so
// detach can reuse run's flag surface without importing its closure variables.
func inlineEnvFromFlags(cmd *cobra.Command) []string {
	if cmd.Flags().Lookup("env") == nil {
		return nil
	}
	values, err := cmd.Flags().GetStringArray("env")
	if err != nil {
		return nil
	}
	return values
}

// ttlString renders a whole-unit duration compactly ("1h", "30m", "45s") for
// the manifest and diagnostics; sub-second values fall back to String().
func ttlString(d time.Duration) string {
	switch {
	case d <= 0:
		return d.String()
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	case d%time.Minute == 0:
		return fmt.Sprintf("%dm", d/time.Minute)
	case d%time.Second == 0:
		return fmt.Sprintf("%ds", d/time.Second)
	default:
		return d.String()
	}
}

func envMap(vars []envVar) map[string]string {
	out := make(map[string]string, len(vars))
	for _, v := range vars {
		out[v.key] = v.value
	}
	return out
}

func manifestFor(d *app.Deps) (detach.Manifest, string, error) {
	p := detach.ManifestPath(d.HistoryDir)
	m, err := detach.LoadManifest(p)
	return m, p, err
}

func saveDetachRecord(d *app.Deps, rec detach.Record) error {
	m, p, err := manifestFor(d)
	if err != nil {
		return err
	}
	m.Runs[rec.ID] = rec
	return detach.SaveManifest(p, m)
}

// jobView is the structured form of one `jobs` row (text and --json share
// the same collected rows).
type jobView struct {
	ID              string `json:"id"`
	Session         string `json:"session"`
	Script          string `json:"script"`
	Status          string `json:"status"`
	ExitCode        string `json:"exit_code"`
	TTL             string `json:"ttl"`
	DurationSeconds int64  `json:"duration_seconds"`
	StartedAt       string `json:"started_at,omitempty"`
}

// jobsCommand polls the Contents API on demand for each locally indexed run.
// It starts nothing and holds nothing open (ADR-001: no local daemon).
func jobsCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:         "jobs",
		Annotations: map[string]string{noTTLEnforcementAnnotation: "true"},
		Short:       "List detached runs with status, exit code and duration",
		Args:        noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			d := depsOf(cmd)
			m, _, err := manifestFor(d)
			if err != nil {
				return errors.New("jobs: " + err.Error())
			}
			if len(m.Runs) == 0 {
				if asJSON {
					b, _ := json.MarshalIndent(struct {
						Schema string    `json:"schema"`
						Count  int       `json:"count"`
						Jobs   []jobView `json:"jobs"`
					}{Schema: "golab/jobs/1", Count: 0, Jobs: []jobView{}}, "", "  ")
					fmt.Fprintln(d.Stdout, string(b))
					return nil
				}
				fmt.Fprintln(d.Stderr, "[colab] No detached runs.")
				return nil
			}
			ids := make([]string, 0, len(m.Runs))
			for id := range m.Runs {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			views := make([]jobView, 0, len(ids))
			for _, id := range ids {
				rec := m.Runs[id]
				status, exitCode, ttlState := "unknown", "-", "unknown"
				deadline, hasDeadline := rec.Deadline()
				reason := ""
				// CLI-03: resolve through GetSession so an expired proxy token
				// is refreshed (or the stale record pruned) before the read.
				s, err := d.GetSession(cmd.Context(), rec.Session)
				if err == nil {
					if client, cErr := d.ContentsFor(s); cErr == nil {
						metaBody, metaErr := client.Read(cmd.Context(), detach.RemoteFile(id, detach.MetaFile))
						exitBody, exitErr := client.Read(cmd.Context(), detach.RemoteFile(id, detach.ExitFile))
						reasonBody, reasonErr := client.Read(cmd.Context(), detach.RemoteFile(id, detach.TTLReasonFile))
						if reasonErr == nil {
							reason = strings.TrimSpace(string(reasonBody.Content))
						}
						// meta.json holds the deadline the remote watchdog
						// enforces; fall back to the local manifest if absent.
						if metaErr == nil && len(metaBody.Content) > 0 {
							var remote detach.Record
							if json.Unmarshal(metaBody.Content, &remote) == nil {
								if rd, ok := remote.Deadline(); ok {
									deadline, hasDeadline = rd, true
								}
							}
						}
						switch {
						case exitErr == nil:
							status = "exited"
							exitCode = strings.TrimSpace(string(exitBody.Content))
							if exitCode == "" {
								exitCode = "-"
							}
						case metaErr == nil:
							status = "running"
						}
					}
				} else if errors.Is(err, state.ErrNotFound) {
					status = "stale"
				}
				// A missing remote file is never a success: the reason marker
				// and the absolute deadline are the only TTL evidence we have.
				now := time.Now()
				switch {
				case reason == detach.TTLExceeded:
					status = "ttl_exceeded"
					ttlState = "exceeded"
				case hasDeadline && !deadline.After(now):
					ttlState = "exceeded"
				case hasDeadline:
					ttlState = "ok"
				}
				dur := time.Since(rec.StartedAt)
				if dur < 0 {
					dur = 0
				}
				view := jobView{
					ID: rec.ID, Session: rec.Session, Script: rec.Script,
					Status: status, ExitCode: exitCode, TTL: ttlState,
					DurationSeconds: int64(dur.Round(time.Second) / time.Second),
				}
				if !rec.StartedAt.IsZero() {
					view.StartedAt = rec.StartedAt.UTC().Format(time.RFC3339)
				}
				views = append(views, view)
			}
			if asJSON {
				b, err := json.MarshalIndent(struct {
					Schema string    `json:"schema"`
					Count  int       `json:"count"`
					Jobs   []jobView `json:"jobs"`
				}{Schema: "golab/jobs/1", Count: len(views), Jobs: views}, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintln(d.Stdout, string(b))
				return nil
			}
			for _, v := range views {
				fmt.Fprintf(d.Stdout, "%s\t%s\texit=%s\tttl=%s\tduration=%s\tsession=%s\tscript=%s\n",
					v.ID, v.Status, v.ExitCode, v.TTL, (time.Duration(v.DurationSeconds) * time.Second).Round(time.Second), v.Session, v.Script)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Emit jobs as one native JSON document on stdout")
	return cmd
}

// logsCommand reads a run's remote log; -f follows with bounded polling.
func logsCommand() *cobra.Command {
	var follow, untilExit bool
	var interval time.Duration
	var maxIterations int
	cmd := &cobra.Command{
		Use:         "logs ID",
		Annotations: map[string]string{noTTLEnforcementAnnotation: "true"},
		Short:       "Show (and optionally follow) a detached run's log",
		Args:        exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			id := args[0]
			m, _, err := manifestFor(d)
			if err != nil {
				return errors.New("logs: " + err.Error())
			}
			rec, ok := m.Runs[id]
			if !ok {
				return fmt.Errorf("Unknown run id %q.", id)
			}
			// CLI-03: refresh an expired proxy token instead of failing the
			// read with credentials the store happened to hold.
			s, err := d.GetSession(cmd.Context(), rec.Session)
			if err != nil {
				return sessionErr(rec.Session, err)
			}
			client, err := d.ContentsFor(s)
			if err != nil {
				return err
			}
			logPath := detach.RemoteFile(id, detach.LogFile)
			exitPath := detach.RemoteFile(id, detach.ExitFile)
			// A log that does not exist YET is an empty log (the job may not
			// have produced output); any other read failure is a real error
			// and must not be reported as an empty log with exit 0 (CLI-03).
			readLog := func() ([]byte, error) {
				model, rErr := client.Read(cmd.Context(), logPath)
				if rErr != nil {
					if errors.Is(rErr, contents.ErrNotFound) {
						return nil, nil
					}
					return nil, rErr
				}
				return model.Content, nil
			}
			printed := 0
			content, err := readLog()
			if err != nil {
				return mapError(fmt.Errorf("logs: read %s: %w", detach.LogFile, err))
			}
			if len(content) > 0 {
				fmt.Fprint(d.Stdout, string(content))
				printed = len(content)
			}
			if !follow {
				return nil
			}
			if interval <= 0 {
				interval = time.Second
			}
			if untilExit {
				maxIterations = 0 // 0 means "until the run's exit file appears"
			} else if maxIterations <= 0 {
				maxIterations = 30
			}
			return followRunLog(cmd, d, client, rec.Session, logPath, exitPath, int64(printed), interval, maxIterations)

		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "Follow the log with bounded polling")
	cmd.Flags().BoolVar(&untilExit, "until-exit", false, "Follow until the run's exit file appears (ignores --max)")
	cmd.Flags().DurationVar(&interval, "interval", time.Second, "Poll interval when following")
	cmd.Flags().IntVar(&maxIterations, "max", 30, "Maximum follow iterations (bounded)")
	return cmd
}

// followRunLog polls a detached run's log with bounded kernel-tail reads
// (vmstat.BuildTailCode via tailPoll, the same engine as `tail -f`): each
// poll transfers only the bytes appended since the last one, instead of
// re-downloading the whole log from byte 0 through the Contents API every
// interval. The Contents plane still owns the exit-marker check, which is
// tested BEFORE each poll — never after sleeping a full interval — so a
// finished run ends the follow immediately.
//
// Cancellation semantics mirror `tail -f`: user cancellation (Ctrl+C) is
// the normal way to stop following, so it exits 0 silently; any other poll
// or attach failure still fails the command.
func followRunLog(cmd *cobra.Command, d *app.Deps, client contents.Client, sessionName, logPath, exitPath string, offset int64, interval time.Duration, maxIterations int) error {
	ctx := cmd.Context()
	cancelled := func(err error) bool {
		return ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
	}
	runner, err := newVMRunner(ctx, d, sessionName)
	if err != nil {
		if cancelled(err) {
			return nil
		}
		return err
	}
	defer runner.Close()
	poll := func() (string, error) {
		chunk, next, err := tailPoll(ctx, runner, logPath, 0, offset, false, 15)
		if err != nil {
			return "", err
		}
		offset = next
		return chunk, nil
	}
	// pollOnce runs one bounded read and maps a cancellation racing it to a
	// clean (empty, nil) result; the caller checks ctx.Err() before reuse.
	pollOnce := func() error {
		chunk, err := poll()
		if err != nil {
			if cancelled(err) {
				return nil
			}
			return err
		}
		fmt.Fprint(d.Stdout, chunk)
		return nil
	}
	for i := 0; maxIterations == 0 || i < maxIterations; i++ {
		if ctx.Err() != nil {
			return nil
		}
		if _, eErr := client.Read(ctx, exitPath); eErr == nil {
			if err := pollOnce(); err != nil {
				return err
			}
			return nil
		}
		if err := pollOnce(); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		if maxIterations > 0 && i == maxIterations-1 {
			break // bounded follow is done; do not sleep a final interval
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
	return nil // bounded: never tail forever
}
