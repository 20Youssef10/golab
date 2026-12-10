package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time" // tier1 TTL + [tier5] status --interval

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/20Youssef10/golab/internal/account"
	"github.com/20Youssef10/golab/internal/app"
	"github.com/20Youssef10/golab/internal/colabapi"
	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/state"
)

var gpuAccelerators = []string{"t4", "l4", "g4", "h100", "a100"}
var tpuAccelerators = []string{"v5e1", "v6e1"}

type runtimeOptions struct {
	variant     colabapi.Variant
	accelerator colabapi.Accelerator
	shape       colabapi.Shape
	// Tier 1 items 2/5: additive TTL metadata and the capacity wait bound.
	ExpiresAt *time.Time
	TTLAction string
}

// resolveRuntimeOptions validates GPU/TPU flags *before* any network call.
// --tpu silently wins when both flags are present (upstream behaviour).
func resolveRuntimeOptions(gpu, tpu string, highMem bool) (runtimeOptions, error) {
	var out runtimeOptions
	switch {
	case tpu != "":
		out.variant = colabapi.VariantTPU
		v, err := parseAccelerator(tpu, tpuAccelerators, "--tpu")
		if err != nil {
			return out, err
		}
		out.accelerator = v
	case gpu != "":
		out.variant = colabapi.VariantGPU
		v, err := parseAccelerator(gpu, gpuAccelerators, "--gpu")
		if err != nil {
			return out, err
		}
		out.accelerator = v
	default:
		out.variant = colabapi.VariantDefault
		out.accelerator = colabapi.AccelNone
	}
	out.shape = colabapi.ShapeStandard
	if highMem {
		if p := colabapi.ResolveAssignShape(out.accelerator, true); p != nil {
			out.shape = *p
		}
	}
	return out, nil
}

func parseAccelerator(value string, allowed []string, flag string) (colabapi.Accelerator, error) {
	lower := strings.ToLower(strings.TrimSpace(value))
	for _, name := range allowed {
		if lower == name {
			return colabapi.Accelerator(strings.ToUpper(name)), nil
		}
	}
	names := make([]string, 0, len(allowed))
	for _, name := range allowed {
		names = append(names, strings.ToUpper(name))
	}
	return "", usagef("[colab] Invalid value for %s: unsupported value '%s'. Supported: %s.",
		flag, value, strings.Join(names, ", "))
}

func highMemOnly(acc colabapi.Accelerator) bool {
	switch acc {
	case colabapi.AccelL4, colabapi.AccelV5E1, colabapi.AccelV6E1:
		return true
	default:
		return false
	}
}

func randomName(prefix string) string {
	id, err := uuid.NewRandom()
	if err != nil {
		return prefix + "000000"
	}
	hex := strings.ReplaceAll(id.String(), "-", "")
	return prefix + hex[:6]
}

// compensatingUnassignTimeout bounds the best-effort runtime release after
// a failed session-record write (B-03): the release is already on its way
// out after an error, so it gets a bounded fresh context rather than
// waiting indefinitely on a hung control plane.
const compensatingUnassignTimeout = 30 * time.Second

// compensatingUnassign releases a just-allocated runtime on a fresh,
// deadline-bounded context derived from Background — never the caller's,
// which may already be cancelled (e.g. Ctrl-C landed during Assign, the
// exact case where the release matters most). This mirrors the teardown(...)
// callers in run.go/env.go/detach.go, which pass context.Background() for
// cleanup after interruption.
func compensatingUnassign(client colabapi.Client, endpoint string) error {
	ctx, cancel := context.WithTimeout(context.Background(), compensatingUnassignTimeout)
	defer cancel()
	return client.Unassign(ctx, endpoint)
}

// createSession allocates and persists a session. Callers translate the two
// friendly allocation failures into their command-specific messages.
func createSession(ctx context.Context, d *app.Deps, name string, opts runtimeOptions) (state.Session, error) {
	client, err := d.ColabClient(ctx)
	if err != nil {
		return state.Session{}, err
	}
	nbh, err := colabapi.RandomNotebookHash()
	if err != nil {
		return state.Session{}, err
	}
	res, err := client.Assign(ctx, colabapi.AssignRequest{
		NotebookHash: nbh,
		Variant:      opts.variant,
		Accelerator:  opts.accelerator,
		Shape:        opts.shape,
	})
	if err != nil {
		return state.Session{}, err
	}
	expiry := res.RuntimeProxyInfo.ExpiresAt(nowUTC())
	created := nowUTC()
	s := state.Session{
		Name: name, Endpoint: res.Endpoint, RuntimeName: res.RuntimeName,
		URL:   res.RuntimeProxyInfo.URL,
		Token: res.RuntimeProxyInfo.Token, TokenExpiresAt: &expiry,
		Variant: string(opts.variant), Accelerator: string(opts.accelerator),
		MachineShape: opts.shape.String(), CreatedAt: &created,
		// Tier 1 item 2: persisted before the record is written so an expiry
		// check can never race with a session that exists without a TTL.
		ExpiresAt: opts.ExpiresAt, TTLAction: opts.TTLAction,
	}
	if err := d.Store.Put(s); err != nil {
		// Assign already created a billable runtime. Release it before
		// propagating so a failed record write cannot orphan a running VM.
		// The release runs on a fresh bounded context (compensatingUnassign):
		// the caller's ctx may already be cancelled by a signal.
		if unassignErr := compensatingUnassign(client, res.Endpoint); unassignErr != nil {
			return state.Session{}, fmt.Errorf(
				"session record write failed: %w; compensating unassign of %s also failed: %w",
				err, res.Endpoint, unassignErr)
		}
		return state.Session{}, fmt.Errorf("session record write failed: %w", err)
	}
	writeEvent(d, name, "session_created", map[string]any{
		"endpoint": s.Endpoint, "variant": s.Variant,
		"accelerator": s.Accelerator, "machine_shape": s.MachineShape,
	})
	return s, nil
}

func mapAssignFailure(err error, opts runtimeOptions) error {
	switch {
	case errors.Is(err, colabapi.ErrTooManyAssignments):
		// B-10 (batch J2): exit-1 branches return bare errors; mapError's
		// generic case adds the [colab] prefix and redacts (identical text).
		return errors.New("Allocation refused (precondition failed). This can mean " +
			"too many active sessions, or a temporary usage or capacity limit for " +
			"the requested runtime. Run `golab stop` to free up a session, wait " +
			"and retry, or try a different accelerator.")
	case errors.Is(err, colabapi.ErrNoQuota):
		return fmt.Errorf("Backend rejected accelerator '%s'. You may not have "+
			"quota or entitlement for this accelerator on your account. Try a "+
			"different one (e.g. --gpu T4) or omit --gpu/--tpu for a CPU runtime.",
			opts.accelerator)
	default:
		return err
	}
}

func newSessionCommand() *cobra.Command {
	var name, gpu, tpu string
	var highMem bool
	var mountDriveRequested bool
	// Tier 1 items 2 and 5: TTL and bounded capacity wait.
	var ttl, waitCapacity time.Duration
	var ttlAction string
	cmd := &cobra.Command{
		Use:   "new",
		Short: "Create a new session",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			if err := validateSessionName(name); err != nil {
				return err
			}
			opts, err := resolveRuntimeOptions(gpu, tpu, highMem)
			if err != nil {
				return err
			}
			// Tier 1 item 2: validate before any allocation; a bad TTL value
			// must never cost a runtime.
			if ttl < 0 || (cmd.Flags().Changed("ttl") && ttl == 0) {
				return usagef("[colab] --ttl must be a positive duration.")
			}
			opts.TTLAction, err = parseTTLAction(ttlAction)
			if err != nil {
				return err
			}
			if ttl > 0 {
				opts.ExpiresAt = ttlExpiry(ttl)
			}
			if waitCapacity < 0 {
				return usagef("[colab] --wait-capacity must not be negative.")
			}
			if name == "" {
				name = randomName("")
			}
			if highMem && highMemOnly(opts.accelerator) {
				fmt.Fprintln(d.Stderr, "[colab] --high-mem ignored: this accelerator only offers one machine shape.")
			}
			if explainRequested(cmd) {
				fmt.Fprintln(d.Stdout, ExplainPlan(cmd, PlanFields{
					Operation: "assign", Method: "POST", API: apiLabel(d),
					Variant: string(opts.variant), Accelerator: string(opts.accelerator),
					Shape: opts.shape.String(), Session: name,
					CreatesSession: true, Billable: true,
				}))
				return nil
			}
			if err := guardBudget(cmd.Context(), d, cmd); err != nil {
				return err
			}
			fmt.Fprintf(d.Stderr, "[colab] Creating session '%s'...\n", name)
			// Tier 1 item 5: bounded retry on capacity refusal only.
			if _, err := createSessionWithCapacityWait(cmd.Context(), d, name, opts, waitCapacity); err != nil {
				return mapAssignFailure(err, opts)
			}
			fmt.Fprintln(d.Stderr, "[colab] Session READY.")
			// Opt-in creation-time mount: the session already exists and is
			// persisted, so a mount failure only warns (redacted) and never
			// fails the creation. Polling replaces the Enter prompt; the
			// --explain path above returns before any of this.
			if mountDriveRequested {
				if err := mountDrive(cmd.Context(), d, cmd, name, "/content/drive", true, true); err != nil {
					fmt.Fprintf(d.Stderr, "[colab] --mount-drive: %s\n", logx.Redact(err.Error()))
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&name, "session", "s", "", "Session name")
	cmd.Flags().BoolVar(&mountDriveRequested, "mount-drive", false, "Mount Google Drive at /content/drive after creating the session (browser consent still required; failures only warn)")
	cmd.Flags().StringVar(&gpu, "gpu", "", "GPU accelerator variant (T4, L4, G4, H100, A100)")
	cmd.Flags().StringVar(&tpu, "tpu", "", "TPU accelerator variant (V5E1, V6E1)")
	cmd.Flags().BoolVar(&highMem, "high-mem", false, "Request a high-RAM machine shape")
	// Tier 1 items 2 and 5 (surgical additions; keep this block together).
	cmd.Flags().DurationVar(&ttl, "ttl", 0, "Local session lifetime (e.g. 2h); checked on every invocation")
	cmd.Flags().StringVar(&ttlAction, "ttl-action", ttlActionWarn, "On expiry: warn (default) or stop")
	cmd.Flags().DurationVar(&waitCapacity, "wait-capacity", 0, "Retry capacity refusals for at most this duration")
	return cmd
}

// sessionView is the structured form shared by `sessions --json` and
// `status --json`. ExpireTime/ExpiresInSeconds are present only when the
// Public API model exposed a real expiry; CreatedAt only for local records
// written after created_at persistence (legacy records omit it).
type sessionView struct {
	Name             string `json:"name"`
	Endpoint         string `json:"endpoint"`
	RuntimeName      string `json:"runtime_name,omitempty"`
	Local            bool   `json:"local"`
	Accelerator      string `json:"accelerator"`
	Variant          string `json:"variant"`
	MachineShape     string `json:"machine_shape"`
	Status           string `json:"status,omitempty"`
	ExpireTime       string `json:"expire_time,omitempty"`
	ExpiresInSeconds int64  `json:"expires_in_seconds,omitempty"`
	CreatedAt        string `json:"created_at,omitempty"`
}

type sessionsDocument struct {
	Schema   string        `json:"schema"`
	Count    int           `json:"count"`
	Sessions []sessionView `json:"sessions"`
}

// buildSessionViews joins server assignments with local records,
// deterministically sorted by name then endpoint.
func buildSessionViews(local map[string]state.Session, assignments []colabapi.ListedAssignment) []sessionView {
	byEndpoint := make(map[string]state.Session, len(local))
	byRuntime := make(map[string]state.Session, len(local))
	for _, s := range local {
		if s.Endpoint != "" {
			byEndpoint[s.Endpoint] = s
		}
		if s.RuntimeName != "" {
			byRuntime[s.RuntimeName] = s
		}
	}
	views := make([]sessionView, 0, len(assignments))
	for _, a := range assignments {
		v := sessionView{
			Name: "?", Endpoint: a.Endpoint, RuntimeName: a.RuntimeName,
			Accelerator: string(a.Accelerator), Variant: a.Variant.String(),
			MachineShape: a.MachineShape.String(),
		}
		if a.ExpiresInSeconds > 0 {
			v.ExpireTime = a.ExpireTime
			v.ExpiresInSeconds = a.ExpiresInSeconds
		}
		var ls *state.Session
		if s, ok := byEndpoint[a.Endpoint]; ok {
			ls = &s
		} else if a.RuntimeName != "" {
			if s, ok := byRuntime[a.RuntimeName]; ok {
				ls = &s
			}
		}
		if ls != nil {
			v.Name = ls.Name
			v.Local = true
			if ls.CreatedAt != nil && !ls.CreatedAt.IsZero() {
				v.CreatedAt = ls.CreatedAt.UTC().Format(time.RFC3339)
			}
			v.Status = "IDLE"
			if ls.Running != nil {
				v.Status = "BUSY (" + *ls.Running + ")"
			}
		}
		views = append(views, v)
	}
	sort.Slice(views, func(i, j int) bool {
		if views[i].Name != views[j].Name {
			return views[i].Name < views[j].Name
		}
		return views[i].Endpoint < views[j].Endpoint
	})
	return views
}

func emitSessionsJSON(d *app.Deps, views []sessionView) error {
	if views == nil {
		views = []sessionView{}
	}
	b, err := json.MarshalIndent(sessionsDocument{Schema: "golab/sessions/1", Count: len(views), Sessions: views}, "", "  ")
	if err != nil {
		return err
	}
	fmt.Fprintln(d.Stdout, string(b))
	return nil
}

// formatRemaining renders a positive remaining lifetime compactly.
func formatRemaining(seconds int64) string {
	d := time.Duration(seconds) * time.Second
	if d >= time.Minute {
		d = d.Round(time.Minute)
	}
	return d.String()
}

// expirySuffix returns the " | Expires in: …" segment, or "" when the
// model exposed no remaining lifetime (never fabricated).
func expirySuffix(seconds int64) string {
	if seconds <= 0 {
		return ""
	}
	return " | Expires in: " + formatRemaining(seconds)
}

func sessionsCommand() *cobra.Command {
	var web, asJSON bool
	cmd := &cobra.Command{
		Use:   "sessions",
		Short: "List all active sessions",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			if web {
				return listWebSessions(cmd, d, asJSON)
			}
			local, assignments, err := d.SyncSessions(cmd.Context())
			if err != nil {
				return err
			}
			if asJSON {
				return emitSessionsJSON(d, buildSessionViews(local, assignments))
			}
			if len(assignments) == 0 {
				fmt.Fprintln(d.Stderr, "[colab] No active sessions found on server.")
				return nil
			}
			names := make(map[string]string, len(local))
			for name, s := range local {
				names[s.Endpoint] = name
			}
			for _, a := range assignments {
				name, ok := names[a.Endpoint]
				if !ok {
					name = "?"
				}
				fmt.Fprintln(d.Stdout, formatSessionLine(name, a.Endpoint,
					string(a.Accelerator), a.Variant.String(), nil, a.MachineShape.String())+expirySuffix(a.ExpiresInSeconds))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&web, "web", false, "List browser-created runtimes discovered from the read-only List on either plane")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Emit sessions as one native JSON document on stdout")
	return cmd
}

// listWebSessions shows every runtime the control plane reports, including
// ones created in the browser that have no local session ("?"). It is a
// read-only List: no sync, refresh write or allocation happens here. A List
// failure names the plane so a restricted plane cannot fake an empty result.
func listWebSessions(cmd *cobra.Command, d *app.Deps, asJSON bool) error {
	client, err := d.ColabClient(cmd.Context())
	if err != nil {
		return err
	}
	assignments, err := client.List(cmd.Context())
	if err != nil {
		return fmt.Errorf("list Web UI runtimes on the %s plane: %w", planeLabel(d), err)
	}
	local, err := d.Store.List()
	if err != nil {
		return err
	}
	if asJSON {
		return emitSessionsJSON(d, buildSessionViews(local, assignments))
	}
	if len(assignments) == 0 {
		fmt.Fprintf(d.Stderr, "[colab] No Web UI runtimes found on the %s plane.\n", planeLabel(d))
		return nil
	}
	names := make(map[string]string, 2*len(local))
	for name, s := range local {
		names[s.Endpoint] = name
		if s.RuntimeName != "" {
			names[s.RuntimeName] = name
		}
	}
	for _, a := range assignments {
		name := "?"
		if n, ok := names[a.Endpoint]; ok {
			name = n
		} else if n, ok := names[a.RuntimeName]; ok {
			name = n
		}
		fmt.Fprintln(d.Stdout, formatSessionLine(name, a.Endpoint,
			string(a.Accelerator), a.Variant.String(), nil, a.MachineShape.String())+expirySuffix(a.ExpiresInSeconds))
	}
	return nil
}

// accountStatusView is one profile row of `status --all-accounts`.
type accountStatusView struct {
	Name         string   `json:"name"`
	Email        string   `json:"email,omitempty"`
	Active       bool     `json:"active"`
	SessionCount int      `json:"session_count"`
	Sessions     []string `json:"sessions"`
}

// statusAllAccounts summarises every configured profile's LOCAL session
// store. It is read-only and local-only: no control-plane request is made
// for any profile (other profiles' credentials are never touched).
func statusAllAccounts(cmd *cobra.Command, d *app.Deps, asJSON bool) error {
	dir, err := accountConfigDir(d)
	if err != nil {
		return err
	}
	reg, err := accountRegistry(d)
	if err != nil {
		return err
	}
	profiles, err := reg.List()
	active := ""
	if errors.Is(err, account.ErrNotInitialized) {
		profiles = []account.Profile{{Name: account.DefaultName}}
		active = account.DefaultName
	} else if err != nil {
		return err
	} else if a, aErr := reg.Active(); aErr == nil {
		active = a
	}
	views := make([]accountStatusView, 0, len(profiles))
	for _, p := range profiles {
		// P3-4: the invocation-active profile's row must count the store
		// this invocation actually opened (d.Store) — an explicit
		// --config override for the default account points elsewhere
		// than the derived path the factory would rebuild.
		var store *state.Store
		var err error
		if p.Name == currentAccountName(d) && d.Store != nil {
			store = d.Store
		} else {
			store, err = d.AccountSessionStore(dir, p.Name)
			if err != nil {
				return err
			}
		}
		sessions, err := store.List()
		if err != nil {
			return errors.New("status --all-accounts: " + p.Name + ": " + err.Error())
		}
		names := make([]string, 0, len(sessions))
		for n := range sessions {
			names = append(names, n)
		}
		sort.Strings(names)
		views = append(views, accountStatusView{
			Name: p.Name, Email: p.Email, Active: p.Name == active,
			SessionCount: len(names), Sessions: names,
		})
	}
	if asJSON {
		b, err := json.MarshalIndent(struct {
			Schema   string              `json:"schema"`
			Count    int                 `json:"count"`
			Accounts []accountStatusView `json:"accounts"`
		}{Schema: "golab/status-accounts/1", Count: len(views), Accounts: views}, "", "  ")
		if err != nil {
			return err
		}
		fmt.Fprintln(d.Stdout, string(b))
		return nil
	}
	for _, v := range views {
		marker := ""
		if v.Active {
			marker = " (active)"
		}
		line := fmt.Sprintf("%s%s: %d session(s)", v.Name, marker, v.SessionCount)
		if len(v.Sessions) > 0 {
			line += ": " + strings.Join(v.Sessions, ", ")
		}
		fmt.Fprintln(d.Stdout, line)
	}
	return nil
}

func statusCommand() *cobra.Command {
	var name string
	var watch, asJSON, allAccounts bool
	var interval time.Duration
	cmd := &cobra.Command{
		Use:         "status",
		Annotations: map[string]string{noTTLEnforcementAnnotation: "true"},
		Short:       "Show session status",
		Args:        noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			if err := validateSessionName(name); err != nil {
				return err
			}
			if watch && interval <= 0 {
				return usagef("[colab] status: --interval must be positive.")
			}
			if watch && asJSON {
				return usagef("[colab] status: --json cannot be combined with --watch.")
			}
			if allAccounts && name != "" {
				return usagef("[colab] status: --all-accounts cannot be combined with --session.")
			}
			if allAccounts && watch {
				return usagef("[colab] status: --all-accounts cannot be combined with --watch.")
			}
			if allAccounts {
				return statusAllAccounts(cmd, d, asJSON)
			}
			// [tier5] --watch reuses the exact same read-only renderer.
			tick := func(ctx context.Context) error {
				local, assignments, err := d.SyncSessions(ctx)
				if err != nil {
					return err
				}
				// `sessions` prints the server-assigned shape; mirror that in
				// `status` at print time. SyncSessions deliberately does not write
				// the shape to disk, so neither do we.
				byEndpoint, byRuntime := indexAssignments(assignments)
				if asJSON {
					views := buildSessionViews(local, assignments)
					if name != "" {
						filtered := views[:0]
						for _, v := range views {
							if v.Name == name {
								filtered = append(filtered, v)
							}
						}
						if len(filtered) == 0 {
							fmt.Fprintf(d.Stderr, "[colab] Session '%s' not found.\n", name)
						}
						return emitSessionsJSON(d, filtered)
					}
					if len(local) == 0 {
						fmt.Fprintln(d.Stderr, "[colab] No active sessions.")
					}
					return emitSessionsJSON(d, views)
				}
				if name != "" {
					s, err := d.Store.Get(name)
					if err != nil {
						if errors.Is(err, state.ErrNotFound) {
							fmt.Fprintf(d.Stderr, "[colab] Session '%s' not found.\n", name)
							return nil
						}
						return err
					}
					printStatus(d, withServerShape(*s, byEndpoint, byRuntime), assignmentForSession(*s, byEndpoint, byRuntime))
					return nil
				}
				if len(local) == 0 {
					fmt.Fprintln(d.Stderr, "[colab] No active sessions.")
					return nil
				}
				// Deterministic order: sorted session names, never Go map
				// iteration order (which changes between runs and breaks
				// golden/pipe-diffed output).
				names := make([]string, 0, len(local))
				for n := range local {
					names = append(names, n)
				}
				sort.Strings(names)
				for _, n := range names {
					printStatus(d, withServerShape(local[n], byEndpoint, byRuntime), assignmentForSession(local[n], byEndpoint, byRuntime))
				}
				return nil
			}
			if watch {
				return watchLoopFn(cmd.Context(), interval, 0, tick)
			}
			return tick(cmd.Context())
		},
	}
	cmd.Flags().StringVarP(&name, "session", "s", "", "Session name")
	cmd.Flags().BoolVar(&watch, "watch", false, "Refresh status until interrupted")                      // [tier5]
	cmd.Flags().DurationVar(&interval, "interval", defaultWatchInterval, "Polling interval for --watch") // [tier5]
	cmd.Flags().BoolVar(&asJSON, "json", false, "Emit status as one native JSON document on stdout")
	cmd.Flags().BoolVar(&allAccounts, "all-accounts", false, "Summarise local session stores across all configured accounts (read-only, no network)")
	return cmd
}

// assignmentForSession resolves the server assignment for display expiry,
// mirroring withServerShape's endpoint-then-runtime matching.
func assignmentForSession(s state.Session, byEndpoint, byRuntime map[string]colabapi.ListedAssignment) colabapi.ListedAssignment {
	if a, ok := byEndpoint[s.Endpoint]; ok {
		return a
	}
	if s.RuntimeName != "" {
		if a, ok := byRuntime[s.RuntimeName]; ok {
			return a
		}
	}
	return colabapi.ListedAssignment{}
}

func printStatus(d *app.Deps, s state.Session, assignment ...colabapi.ListedAssignment) {
	status := "IDLE"
	if s.Running != nil {
		status = "BUSY (" + *s.Running + ")"
	}
	var expiresIn int64
	if len(assignment) > 0 {
		expiresIn = assignment[0].ExpiresInSeconds
	}
	fmt.Fprintln(d.Stdout, formatSessionLine(s.Name, s.Endpoint, s.Accelerator,
		s.Variant, &status, s.MachineShape)+expirySuffix(expiresIn))
	if le := s.LastExecution; le != nil {
		cell := ""
		if le.Value != nil && *le.Value != "" {
			cell = " | Cell: " + *le.Value
		}
		fmt.Fprintf(d.Stdout, "  Last Execution: %s%s at %s\n", le.Kind, cell, le.At)
	}
}

// indexAssignments indexes server assignments the same way SyncSessions
// matches local sessions: by endpoint first, then by runtime name.
func indexAssignments(assignments []colabapi.ListedAssignment) (map[string]colabapi.ListedAssignment, map[string]colabapi.ListedAssignment) {
	byEndpoint := make(map[string]colabapi.ListedAssignment, len(assignments))
	byRuntime := make(map[string]colabapi.ListedAssignment, len(assignments))
	for _, a := range assignments {
		byEndpoint[a.Endpoint] = a
		if a.RuntimeName != "" {
			byRuntime[a.RuntimeName] = a
		}
	}
	return byEndpoint, byRuntime
}

// withServerShape returns a display-only copy of s carrying the shape the
// server actually assigned. When there is no matching assignment the local
// value is kept. It never writes to the store, so the on-disk schema and
// values are unchanged.
func withServerShape(s state.Session, byEndpoint, byRuntime map[string]colabapi.ListedAssignment) state.Session {
	a, ok := byEndpoint[s.Endpoint]
	if !ok && s.RuntimeName != "" {
		a, ok = byRuntime[s.RuntimeName]
	}
	if ok {
		s.MachineShape = a.MachineShape.String()
	}
	return s
}

// verifyStopped re-reads GET /tun/m/assignments once and reports any stopped
// session that is still present. A survivor maps to exit code 1.
func verifyStopped(ctx context.Context, d *app.Deps, stopped []state.Session) error {
	client, err := d.ColabClient(ctx)
	if err != nil {
		return err
	}
	assignments, err := client.List(ctx)
	if err != nil {
		return err
	}
	for _, a := range assignments {
		for _, s := range stopped {
			if state.MatchAssignment(s, a.Endpoint, a.RuntimeName) {
				return fmt.Errorf("Session '%s' still assigned at %s.", s.Name, a.Endpoint)
			}
		}
	}
	return nil
}

// stopOne terminates one session: kernel (best effort), backend, local state.
func stopOne(ctx context.Context, d *app.Deps, name string, s state.Session, quiet bool) error {
	if !quiet {
		fmt.Fprintf(d.Stderr, "[colab] Stopping session '%s'...\n", name)
	}
	if s.KernelID != "" {
		if kernel, err := d.RuntimeFor(ctx, &s); err == nil {
			_ = kernel.Shutdown(ctx)
			_ = kernel.Close()
		}
	}
	client, err := d.ColabClient(ctx)
	if err == nil {
		err = client.UnassignRuntime(ctx, s.Endpoint, s.RuntimeName)
	}
	// Local state is always removed, even when the backend is already gone.
	_ = d.Store.Delete(name)
	writeEvent(d, name, "session_terminated", map[string]any{"reason": "user_requested"})
	return err
}

func stopCommand() *cobra.Command {
	var name string
	var all bool
	var verify bool
	cmd := &cobra.Command{
		Use:         "stop",
		Annotations: map[string]string{noTTLEnforcementAnnotation: "true"},
		Short:       "Stop a session, or all sessions with --all",
		Args:        noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			if err := validateSessionName(name); err != nil {
				return err
			}
			if all {
				local, _, err := d.SyncSessions(cmd.Context())
				if err != nil {
					return err
				}
				if len(local) == 0 {
					fmt.Fprintln(d.Stderr, "[colab] No active sessions.")
					return nil
				}
				names := make([]string, 0, len(local))
				for n := range local {
					names = append(names, n)
				}
				sort.Strings(names)
				if !assumeYes(cmd) {
					ok, err := confirmPrompt(d, fmt.Sprintf("[colab] Stop %d session(s)? [y/N] ", len(local)),
						"Refusing to stop all sessions: stdin is not a TTY. Re-run with --yes (or set COLAB_ASSUME_YES=1) to confirm.")
					if err != nil {
						return err
					}
					if !ok {
						fmt.Fprintln(d.Stderr, "[colab] Aborted.")
						return nil
					}
				}
				var stoppedCount int
				var failed []string
				for _, n := range names {
					if err := stopOne(cmd.Context(), d, n, local[n], false); err != nil {
						fmt.Fprintf(d.Stderr, "[colab] Failed to stop session '%s': %s\n", n, logx.Redact(err.Error()))
						failed = append(failed, n)
						continue
					}
					stoppedCount++
					fmt.Fprintf(d.Stderr, "[colab] Stopped session '%s'.\n", n)
				}
				fmt.Fprintf(d.Stderr, "[colab] Stopped %d session(s).\n", stoppedCount)
				if len(failed) > 0 {
					return fmt.Errorf("Failed to stop session(s): %s.", strings.Join(failed, ", "))
				}
				if verify {
					stopped := make([]state.Session, 0, len(local))
					for _, n := range names {
						stopped = append(stopped, local[n])
					}
					if err := verifyStopped(cmd.Context(), d, stopped); err != nil {
						return err
					}
					fmt.Fprintf(d.Stderr, "[colab] Verified: all %d session(s) are no longer assigned.\n", len(local))
				}
				return nil
			}
			if name == "" {
				s, err := d.ResolveSession(cmd.Context(), "")
				if err != nil {
					return err
				}
				name = s.Name
			}
			s, err := d.Store.Get(name)
			if err != nil {
				if errors.Is(err, state.ErrNotFound) {
					fmt.Fprintf(d.Stderr, "[colab] Session '%s' not found.\n", name)
					return nil
				}
				return err
			}
			if err := stopOne(cmd.Context(), d, name, *s, false); err != nil {
				return err
			}
			fmt.Fprintln(d.Stderr, "[colab] Session terminated.")
			if verify {
				if err := verifyStopped(cmd.Context(), d, []state.Session{*s}); err != nil {
					return err
				}
				fmt.Fprintf(d.Stderr, "[colab] Verified: session '%s' is no longer assigned.\n", name)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&name, "session", "s", "", "Session name")
	cmd.Flags().BoolVar(&all, "all", false, "Stop all active sessions")
	cmd.Flags().BoolVar(&verify, "verify", false, "Verify after stopping that no assignment remains")
	return cmd
}

func restartKernelCommand() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "restart-kernel",
		Short: "Restart a session's kernel",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			if err := validateSessionName(name); err != nil {
				return err
			}
			s, err := d.ResolveSession(cmd.Context(), name)
			if err != nil {
				return sessionErr(name, err)
			}
			kernel, err := d.RuntimeFor(cmd.Context(), s)
			if err != nil {
				return pruneLost(d, s.Name, err)
			}
			defer func() { _ = kernel.Close() }()
			if err := kernel.Restart(cmd.Context()); err != nil {
				return pruneLost(d, s.Name, err)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&name, "session", "s", "", "Session name")
	return cmd
}

func registerSessionCommands(root *cobra.Command) {
	root.AddCommand(newSessionCommand())
	root.AddCommand(sessionsCommand())
	root.AddCommand(restartKernelCommand())
	root.AddCommand(statusCommand())
	root.AddCommand(stopCommand())
}
