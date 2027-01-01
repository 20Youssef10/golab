package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/20Youssef10/golab/internal/agentinstall"
)

// Each input type is also its tool's JSON Schema. Fields without omitempty
// are required; jsonschema tags become property descriptions (the SDK infers
// the schema with github.com/google/jsonschema-go).
type noInput struct{}

type sessionsInput struct{}

type statusInput struct {
	Session *string `json:"session,omitempty" jsonschema:"Optional session name; omit to resolve the current session"`
}

type usageInput struct{}

type costInput struct {
	Since *string `json:"since,omitempty" jsonschema:"Optional Go duration window for the report, e.g. 24h or 30m"`
}

type reapInput struct {
	OlderThan *string `json:"older_than,omitempty" jsonschema:"Prune local records older than this Go duration; CLI default 2h"`
	DryRun    *bool   `json:"dry_run,omitempty" jsonschema:"Preview only (default true). Set false to actually delete records; then confirm is required"`
	Confirm   bool    `json:"confirm,omitempty" jsonschema:"Required to perform mutations; set true only when dry_run is false"`
}

func (in reapInput) isConfirmed() bool {
	return in.Confirm || in.DryRun == nil || *in.DryRun
}

type newInput struct {
	Session      *string `json:"session,omitempty" jsonschema:"Local name for the new runtime"`
	GPU          *string `json:"gpu,omitempty" jsonschema:"GPU accelerator variant: T4, L4, G4, H100 or A100"`
	TPU          *string `json:"tpu,omitempty" jsonschema:"TPU accelerator variant: V5E1 or V6E1"`
	HighMem      bool    `json:"high_mem,omitempty" jsonschema:"Request a high-RAM machine shape"`
	TTL          *string `json:"ttl,omitempty" jsonschema:"Local session lifetime as a Go duration, e.g. 2h"`
	TTLAction    *string `json:"ttl_action,omitempty" jsonschema:"On expiry: warn (default) or stop"`
	WaitCapacity *string `json:"wait_capacity,omitempty" jsonschema:"Retry capacity refusals for at most this Go duration"`
	Confirm      bool    `json:"confirm,omitempty" jsonschema:"Required: allocating a VM is billable and changes external state"`
}

func (in newInput) isConfirmed() bool { return in.Confirm }

type execInput struct {
	Session *string  `json:"session,omitempty" jsonschema:"Session to attach to; omit to resolve the current session"`
	Code    string   `json:"code,omitempty" jsonschema:"Python source sent to the kernel over stdin, never through argv"`
	File    *string  `json:"file,omitempty" jsonschema:"Optional local .py or .ipynb file; mutually exclusive with code"`
	Cell    *string  `json:"cell,omitempty" jsonschema:"Optional notebook cell selector (0-based index, cell id, or # @title label); requires file to be a .ipynb and runs only the selected cell(s)"`
	Timeout *float64 `json:"timeout,omitempty" jsonschema:"Seconds without kernel output before failing; 0 disables"`
	Env     []string `json:"env,omitempty" jsonschema:"Environment variables in KEY=VALUE form set in the kernel; values are sent as-is, do not put secrets here"`
	Secret  []string `json:"secret,omitempty" jsonschema:"Credential NAMES injected from the process environment or keyring; values are never echoed"`
	EnvFile []string `json:"env_file,omitempty" jsonschema:"Paths to mode-0600 KEY=VALUE files loaded into the kernel"`
	Confirm bool     `json:"confirm,omitempty" jsonschema:"Required: executing code changes remote state and may incur cost"`
}

func (in execInput) isConfirmed() bool { return in.Confirm }

type runInput struct {
	Script     string   `json:"script" jsonschema:"Local Python script or .ipynb path to execute on a fresh VM"`
	Session    *string  `json:"session,omitempty" jsonschema:"Ephemeral session name"`
	GPU        *string  `json:"gpu,omitempty" jsonschema:"GPU accelerator variant"`
	TPU        *string  `json:"tpu,omitempty" jsonschema:"TPU accelerator variant"`
	HighMem    bool     `json:"high_mem,omitempty" jsonschema:"Request a high-RAM machine shape"`
	Keep       bool     `json:"keep,omitempty" jsonschema:"Keep the VM after the script finishes (the default tears it down)"`
	Timeout    *float64 `json:"timeout,omitempty" jsonschema:"Seconds without kernel output before failing"`
	Env        []string `json:"env,omitempty" jsonschema:"Environment variables in KEY=VALUE form set in the kernel; do not put secrets here"`
	Param      []string `json:"param,omitempty" jsonschema:"Notebook parameters in NAME=VALUE form (repeatable)"`
	ParamsFile *string  `json:"params_file,omitempty" jsonschema:"JSON/YAML notebook params file"`
	Lockfile   *string  `json:"lockfile,omitempty" jsonschema:"Environment lockfile verified before allocation"`
	Bundle     bool     `json:"bundle,omitempty" jsonschema:"Record a provenance manifest for this run"`
	Out        *string  `json:"out,omitempty" jsonschema:"Provenance manifest path when bundle is true"`
	MaxCU      *float64 `json:"max_cu,omitempty" jsonschema:"Minimum compute-unit balance to maintain; 0 disables"`
	Enforce    bool     `json:"enforce,omitempty" jsonschema:"Interrupt and stop the run when max_cu is breached"`
	Secret     []string `json:"secret,omitempty" jsonschema:"Credential NAMES injected from the environment or keyring"`
	EnvFile    []string `json:"env_file,omitempty" jsonschema:"Paths to mode-0600 KEY=VALUE files"`
	Confirm    bool     `json:"confirm,omitempty" jsonschema:"Required: run allocates a billable VM"`
}

func (in runInput) isConfirmed() bool { return in.Confirm }

type stopInput struct {
	Session *string `json:"session,omitempty" jsonschema:"Session to release; omit to resolve the current session"`
	All     bool    `json:"all,omitempty" jsonschema:"Stop every active session (broader effect than session)"`
	Verify  bool    `json:"verify,omitempty" jsonschema:"Verify after stopping that no assignment remains"`
	Confirm bool    `json:"confirm,omitempty" jsonschema:"Required: stopping releases a runtime and destroys its state"`
}

func (in stopInput) isConfirmed() bool { return in.Confirm }

type psInput struct {
	Session *string  `json:"session,omitempty" jsonschema:"Session whose kernel processes are listed"`
	Timeout *float64 `json:"timeout,omitempty" jsonschema:"Seconds without output before failing"`
}

type catInput struct {
	Session *string `json:"session,omitempty" jsonschema:"Session containing the remote file"`
	Path    string  `json:"path" jsonschema:"Remote Linux path, usually under /content"`
}

type tailInput struct {
	Session *string  `json:"session,omitempty" jsonschema:"Session containing the remote file"`
	Path    string   `json:"path" jsonschema:"Remote Linux path to read"`
	Lines   *int     `json:"lines,omitempty" jsonschema:"Number of trailing lines for the initial read; CLI default 10"`
	Timeout *float64 `json:"timeout,omitempty" jsonschema:"Seconds without output before failing"`
}

type grepInput struct {
	Session    *string `json:"session,omitempty" jsonschema:"Session to search"`
	Pattern    string  `json:"pattern" jsonschema:"Search pattern (a literal or regular expression as supported by the CLI)"`
	Path       string  `json:"path" jsonschema:"Remote path or directory to search"`
	IgnoreCase bool    `json:"ignore_case,omitempty" jsonschema:"Case-insensitive matching"`
	Glob       *string `json:"glob,omitempty" jsonschema:"Only search files matching this glob, e.g. *.py"`
	MaxMatches *int    `json:"max_matches,omitempty" jsonschema:"Maximum matching lines returned; CLI default 200"`
}

type duInput struct {
	Session    *string `json:"session,omitempty" jsonschema:"Session to inspect"`
	Path       string  `json:"path" jsonschema:"Remote path whose sizes are reported"`
	MaxEntries *int    `json:"max_entries,omitempty" jsonschema:"Maximum entries reported; CLI default 200"`
}

type findInput struct {
	Session    *string `json:"session,omitempty" jsonschema:"Session to search"`
	Name       string  `json:"name" jsonschema:"File name pattern to locate"`
	MaxResults *int    `json:"max_results,omitempty" jsonschema:"Maximum paths returned; CLI default 200"`
}

type fetchInput struct {
	Session *string  `json:"session,omitempty" jsonschema:"Session receiving the file"`
	URL     string   `json:"url" jsonschema:"HTTPS URL to download on the VM"`
	Dest    *string  `json:"dest,omitempty" jsonschema:"Optional remote destination path"`
	SHA256  *string  `json:"sha256,omitempty" jsonschema:"Expected SHA-256 hex digest of the download"`
	Timeout *float64 `json:"timeout,omitempty" jsonschema:"Download timeout in seconds; CLI default 600"`
	Confirm bool     `json:"confirm,omitempty" jsonschema:"Required: fetch writes to the VM and can incur network cost"`
}

func (in fetchInput) isConfirmed() bool { return in.Confirm }

type resumeInput struct {
	Session *string  `json:"session,omitempty" jsonschema:"Session holding the interrupted execution"`
	Timeout *float64 `json:"timeout,omitempty" jsonschema:"Seconds without kernel output before failing"`
	Confirm bool     `json:"confirm,omitempty" jsonschema:"Required: resuming recovers an interrupted execution without resubmitting code"`
}

func (in resumeInput) isConfirmed() bool { return in.Confirm }

type logsInput struct {
	ID string `json:"id" jsonschema:"Detached run ID printed by jobs; this tool does not follow the log"`
}

type waitInput struct {
	Session *string  `json:"session,omitempty" jsonschema:"Session to wait on"`
	For     *string  `json:"for,omitempty" jsonschema:"Wait condition: kernel, idle or ready (default ready)"`
	Timeout *float64 `json:"timeout,omitempty" jsonschema:"Maximum seconds to wait; CLI default 300"`
}

type doctorInput struct {
	Section  *string `json:"section,omitempty" jsonschema:"Only report one section: config, auth, api, update or wire"`
	Fixtures *string `json:"fixtures,omitempty" jsonschema:"Directory of captured wire fixtures to inventory"`
	Timeout  *string `json:"timeout,omitempty" jsonschema:"Hard deadline for live probes as a Go duration"`
}

type compatInput struct{}

// lsInput drives the read-only colab_ls tool.
type lsInput struct {
	Session *string `json:"session,omitempty" jsonschema:"Session to inspect; omit to resolve the current session"`
	Path    *string `json:"path,omitempty" jsonschema:"Remote directory path; CLI default content"`
}

// budgetInput drives the read-only colab_budget tool. It reports a decision
// and never allocates.
type budgetInput struct {
	Profile     *string  `json:"profile,omitempty" jsonschema:"Optional golab.yaml profile file"`
	ProfileName *string  `json:"profile_name,omitempty" jsonschema:"Named profile inside golab.yaml"`
	MinBalance  *float64 `json:"min_balance,omitempty" jsonschema:"Minimum compute-unit balance to keep in reserve"`
	MaxBalance  *float64 `json:"max_balance,omitempty" jsonschema:"Legacy alias of min_balance"`
	MaxHourly   *float64 `json:"max_hourly,omitempty" jsonschema:"Advisory maximum compute units per hour"`
	Enforce     bool     `json:"enforce,omitempty" jsonschema:"Return a non-zero exit when the decision is denied"`
}

// auditInput drives the read-only local security audit.
type auditInput struct{}

// stateInput drives the read-only state migration report. --apply is
// deliberately not exposed: the MCP surface never rewrites sessions.json.
type stateInput struct{}

// logInput drives the read-only session event history view. Following is not
// exposed so every tool call terminates.
type logInput struct {
	Session   *string `json:"session,omitempty" jsonschema:"Session whose history is read; omit to list sessions with history"`
	EventType *string `json:"event_type,omitempty" jsonschema:"Only events of this type"`
	Lines     *int    `json:"lines,omitempty" jsonschema:"Return at most this many trailing events"`
}

// uploadInput drives the mutating colab_upload tool.
type uploadInput struct {
	Session   *string `json:"session,omitempty" jsonschema:"Session receiving the file(s)"`
	Local     string  `json:"local" jsonschema:"Local file or directory path on the host"`
	Remote    string  `json:"remote" jsonschema:"Remote destination path under /content"`
	Recursive bool    `json:"recursive,omitempty" jsonschema:"Upload a directory recursively"`
	Confirm   bool    `json:"confirm,omitempty" jsonschema:"Required: upload writes remote state"`
}

func (in uploadInput) isConfirmed() bool { return in.Confirm }

// downloadInput drives the mutating colab_download tool.
type downloadInput struct {
	Session   *string `json:"session,omitempty" jsonschema:"Session containing the remote path"`
	Remote    string  `json:"remote" jsonschema:"Remote file or directory path"`
	Local     string  `json:"local" jsonschema:"Local destination path"`
	Recursive bool    `json:"recursive,omitempty" jsonschema:"Download a directory recursively"`
	Confirm   bool    `json:"confirm,omitempty" jsonschema:"Required: download writes local state"`
}

func (in downloadInput) isConfirmed() bool { return in.Confirm }

// rmInput drives the destructive colab_rm tool.
type rmInput struct {
	Session *string `json:"session,omitempty" jsonschema:"Session containing the remote path"`
	Path    string  `json:"path" jsonschema:"Remote path to remove"`
	Confirm bool    `json:"confirm,omitempty" jsonschema:"Required: deletion cannot be undone"`
}

func (in rmInput) isConfirmed() bool { return in.Confirm }

// restartKernelInput drives colab_restart_kernel.
type restartKernelInput struct {
	Session *string `json:"session,omitempty" jsonschema:"Session whose kernel is restarted"`
	Confirm bool    `json:"confirm,omitempty" jsonschema:"Required: restarting discards in-memory kernel state"`
}

func (in restartKernelInput) isConfirmed() bool { return in.Confirm }

// envFreezeInput drives colab_env_freeze, which writes a local lockfile after
// probing the session's Python environment.
type envFreezeInput struct {
	Session *string `json:"session,omitempty" jsonschema:"Session to probe"`
	Out     string  `json:"out" jsonschema:"Local lockfile destination path"`
	Confirm bool    `json:"confirm,omitempty" jsonschema:"Required: freeze writes a local file"`
}

func (in envFreezeInput) isConfirmed() bool { return in.Confirm }

// attachInput drives colab_attach, which adopts browser-created runtimes into
// local session records without allocating.
type attachInput struct {
	Runtime *string `json:"runtime,omitempty" jsonschema:"Runtime name (runtimes/r-...), id or endpoint; required unless all or refresh is set"`
	Session *string `json:"session,omitempty" jsonschema:"Local session name (only with runtime)"`
	All     bool    `json:"all,omitempty" jsonschema:"Import every discovered Web UI runtime not already attached"`
	Refresh bool    `json:"refresh,omitempty" jsonschema:"Refresh proxy token, URL and expiry of attached runtimes"`
	Confirm bool    `json:"confirm,omitempty" jsonschema:"Required: attach changes local session state"`
}

func (in attachInput) isConfirmed() bool { return in.Confirm }

// syncInput drives colab_sync. Dry-run is the default and needs no
// confirmation; --apply writes and is confirm-gated.
type syncInput struct {
	Session   *string `json:"session,omitempty" jsonschema:"Session to sync with"`
	Local     string  `json:"local" jsonschema:"Local directory path"`
	Remote    string  `json:"remote" jsonschema:"Remote directory path (relative to the VM workspace)"`
	Direction *string `json:"direction,omitempty" jsonschema:"Sync direction: up, down or both (default both)"`
	Apply     bool    `json:"apply,omitempty" jsonschema:"Perform the planned changes (default false: dry-run)"`
	Delete    bool    `json:"delete,omitempty" jsonschema:"Allow deletions of files missing on the other side"`
	Confirm   bool    `json:"confirm,omitempty" jsonschema:"Required when apply is true"`
}

func (in syncInput) isConfirmed() bool { return in.Confirm }

func (in syncInput) gate() error {
	if in.Direction != nil {
		switch strings.ToLower(*in.Direction) {
		case "up", "down", "both":
		default:
			return errors.New("colab_sync direction must be up, down or both")
		}
	}
	if !in.Apply {
		return nil
	}
	return requireConfirm("colab_sync", in)
}

// installInput drives colab_install, which installs Python packages on the VM.
type installInput struct {
	Session     *string  `json:"session,omitempty" jsonschema:"Session whose environment is changed"`
	Packages    []string `json:"packages,omitempty" jsonschema:"Package specifiers passed to pip/uv"`
	Requirement *string  `json:"requirement,omitempty" jsonschema:"Local requirements file uploaded and installed"`
	Confirm     bool     `json:"confirm,omitempty" jsonschema:"Required: install mutates the remote environment"`
}

func (in installInput) isConfirmed() bool { return in.Confirm }

// drivemountInput drives colab_drivemount.
type drivemountInput struct {
	Session        *string `json:"session,omitempty" jsonschema:"Session in which Drive is mounted"`
	Path           *string `json:"path,omitempty" jsonschema:"Mount path; CLI default /content/drive"`
	WaitForConsent bool    `json:"wait_for_consent,omitempty" jsonschema:"Wait for the browser consent handshake"`
	Confirm        bool    `json:"confirm,omitempty" jsonschema:"Required: mounting changes remote state and may open a browser consent flow"`
}

func (in drivemountInput) isConfirmed() bool { return in.Confirm }

// detachInput drives colab_detach: submit a run that survives the CLI process.
//
// There is deliberately no ttl_action: `golab run --detach` never defined
// --ttl-action (MCP-03). A detached run's --ttl is a hard deadline enforced by
// a remote watchdog that stops the job (ADR-001), so there is no "warn"
// alternative to choose, and forwarding a flag the CLI rejects failed every
// call that set one.
type detachInput struct {
	Script  string  `json:"script" jsonschema:"Local Python script path to execute on a fresh VM (.ipynb is not supported by detached runs; use colab_run)"`
	Session *string `json:"session,omitempty" jsonschema:"Ephemeral session name"`
	GPU     *string `json:"gpu,omitempty" jsonschema:"GPU accelerator variant: T4, L4, G4, H100 or A100"`
	TPU     *string `json:"tpu,omitempty" jsonschema:"TPU accelerator variant: V5E1 or V6E1"`
	HighMem bool    `json:"high_mem,omitempty" jsonschema:"Request a high-RAM machine shape"`
	// The CLI requires --ttl for every detached run so a forgotten job cannot
	// bill forever; the remote watchdog stops the job when it elapses.
	TTL     *string  `json:"ttl,omitempty" jsonschema:"Required job deadline as a Go duration, e.g. 2h; a remote watchdog stops the job when it elapses"`
	Env     []string `json:"env,omitempty" jsonschema:"Environment variables in KEY=VALUE form; do not put secrets here"`
	Confirm bool     `json:"confirm,omitempty" jsonschema:"Required: a detached run allocates a billable VM"`
}

func (in detachInput) isConfirmed() bool { return in.Confirm }

// bundleRecordInput drives the local-only colab_bundle_record tool.
type bundleRecordInput struct {
	Out         string   `json:"out" jsonschema:"Destination manifest path"`
	Root        *string  `json:"root,omitempty" jsonschema:"Local root used to store relative input paths"`
	Files       []string `json:"files,omitempty" jsonschema:"Local input files to hash into the manifest"`
	Env         []string `json:"env,omitempty" jsonschema:"Environment inputs in KEY=VALUE form; secret-shaped keys are rejected"`
	Accelerator *string  `json:"accelerator,omitempty" jsonschema:"Recorded accelerator (default NONE)"`
	Variant     *string  `json:"variant,omitempty" jsonschema:"Recorded variant (default DEFAULT)"`
	Shape       *string  `json:"shape,omitempty" jsonschema:"Recorded machine shape (default STANDARD)"`
	Confirm     bool     `json:"confirm,omitempty" jsonschema:"Required: record writes a local manifest"`
}

func (in bundleRecordInput) isConfirmed() bool { return in.Confirm }

// bundleVerifyInput drives colab_bundle_verify. Re-checking the environment
// allocates a fresh VM, so --env is confirm-gated.
type bundleVerifyInput struct {
	Manifest  string  `json:"manifest" jsonschema:"Local manifest path to verify"`
	FilesRoot *string `json:"files_root,omitempty" jsonschema:"Local root for re-hashing recorded input files"`
	Env       bool    `json:"env,omitempty" jsonschema:"Re-check the recorded environment in a FRESH VM (billable)"`
	Confirm   bool    `json:"confirm,omitempty" jsonschema:"Required when env is true"`
}

func (in bundleVerifyInput) isConfirmed() bool { return in.Confirm }

func (in bundleVerifyInput) gate() error {
	if in.Env {
		return requireConfirm("colab_bundle_verify", in)
	}
	return nil
}

// updateInput drives colab_update. "check" is read-only; "install" verifies
// and installs a signed release and is gated.
type updateInput struct {
	Action  string `json:"action" jsonschema:"check (default) reads release state without changing anything; install verifies and installs a signed update and requires confirm:true"`
	Confirm bool   `json:"confirm,omitempty" jsonschema:"Required when action is install; check never needs confirmation"`
}

func (in updateInput) isConfirmed() bool { return in.Confirm }

func (in updateInput) gate() error {
	switch strings.ToLower(in.Action) {
	case "", "check":
		return nil
	case "install":
		return requireConfirm("colab_update", in)
	default:
		return errors.New("colab_update action must be check or install")
	}
}

// installMCPInput drives colab_install_mcp. Writes happen only in auto mode
// with dry_run:false; manual mode returns a snippet and writes nothing.
type installMCPInput struct {
	Agents    []string `json:"agents,omitempty" jsonschema:"Agent names (opencode, claude-code, cursor, gemini, codex, vscode) or [all]; empty means all"`
	Transport string   `json:"transport,omitempty" jsonschema:"stdio (default) or http"`
	Addr      string   `json:"addr,omitempty" jsonschema:"HTTP listen address when transport is http"`
	GolabBin  string   `json:"golab_bin,omitempty" jsonschema:"Absolute path to the golab binary written into stdio configs (spawned as golab mcp --transport stdio); required for stdio entries, not required for http remote entries"`
	Mode      string   `json:"mode,omitempty" jsonschema:"auto (default) writes configs; manual returns the exact snippet and writes nothing"`
	DryRun    *bool    `json:"dry_run,omitempty" jsonschema:"Preview only (default true). Set false to write configs in auto mode"`
	Confirm   bool     `json:"confirm,omitempty" jsonschema:"Required when dry_run is false in auto mode, because configs are written"`
}

func (in installMCPInput) isConfirmed() bool { return in.Confirm }

func (in installMCPInput) gate() error {
	mode := strings.ToLower(in.Mode)
	if mode != "" && mode != "auto" && mode != "manual" {
		return errors.New("colab_install_mcp mode must be auto or manual")
	}
	if (in.DryRun == nil || *in.DryRun) || mode == "manual" {
		return nil
	}
	return requireConfirm("colab_install_mcp", in)
}

// installSkillsInput drives colab_install_skills. Dry-run is the default.
type installSkillsInput struct {
	Targets []string `json:"targets,omitempty" jsonschema:"Skill targets: agent names, unified, project, or [all]; empty means unified"`
	DryRun  *bool    `json:"dry_run,omitempty" jsonschema:"Preview only (default true). Set false to copy the two portable skills"`
	Confirm bool     `json:"confirm,omitempty" jsonschema:"Required when dry_run is false, because skill files are written"`
}

func (in installSkillsInput) isConfirmed() bool { return in.Confirm }

func (in installSkillsInput) gate() error {
	if in.DryRun == nil || *in.DryRun {
		return nil
	}
	return requireConfirm("colab_install_skills", in)
}

type confirmable interface{ isConfirmed() bool }

func requireConfirm(tool string, in confirmable) error {
	if in.isConfirmed() {
		return nil
	}
	return fmt.Errorf("%s is billable/destructive and changes external state; pass confirm: true to proceed", tool)
}

func registerTools(s *mcp.Server, r *Runner, cfg Config) {
	// Read-only tools: no confirm, readOnlyHint=true, no external mutation.
	register(s, r, &mcp.Tool{
		Name:        "colab_sessions",
		Description: "Read-only: list active Colab sessions. Does not allocate, stop or modify anything.",
		Annotations: readOnly("List active sessions"),
	}, nil, func(sessionsInput) invocation { return invocation{command: "sessions"} })

	register(s, r, &mcp.Tool{
		Name:        "colab_status",
		Description: "Read-only: show the status of one local session, or the current session when name is omitted. No state is changed.",
		Annotations: readOnly("Show session status"),
	}, nil, func(in statusInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		return invocation{command: "status", flags: f}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_usage",
		Description: "Read-only: show the account compute-unit usage rate and balance. No state is changed.",
		Annotations: readOnly("Show compute-unit usage"),
	}, nil, func(usageInput) invocation { return invocation{command: "usage"} })

	register(s, r, &mcp.Tool{
		Name:        "colab_cost",
		Description: "Read-only: report compute-unit cost samples for the requested window. No state is changed.",
		Annotations: readOnly("Report compute-unit cost"),
	}, nil, func(in costInput) invocation {
		f := newFlags()
		strFlag(&f, "since", ptrStr(in.Since))
		return invocation{command: "cost", flags: f}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_ps",
		Description: "Read-only: snapshot kernel processes of a session. No state is changed.",
		Annotations: readOnly("List kernel processes"),
	}, nil, func(in psInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		floatFlag(&f, "timeout", in.Timeout)
		boolFlag(&f, "json", true)
		return invocation{command: "ps", flags: f}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_cat",
		Description: "Read-only: print a remote file from a session. Nothing is written on the VM.",
		Annotations: readOnly("Read a remote file"),
	}, nil, func(in catInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		return invocation{command: "cat", flags: f, positional: []string{in.Path}}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_tail",
		Description: "Read-only: read trailing lines of a remote file. This tool never follows the file, so it terminates.",
		Annotations: readOnly("Tail a remote file"),
	}, nil, func(in tailInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		intFlag(&f, "lines", in.Lines)
		floatFlag(&f, "timeout", in.Timeout)
		return invocation{command: "tail", flags: f, positional: []string{in.Path}}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_grep",
		Description: "Read-only: search files on the VM for a pattern and return matching lines. No state is changed.",
		Annotations: readOnly("Search remote files"),
	}, nil, func(in grepInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		boolFlag(&f, "ignore-case", in.IgnoreCase)
		strFlag(&f, "glob", ptrStr(in.Glob))
		intFlag(&f, "max-matches", in.MaxMatches)
		return invocation{command: "grep", flags: f, positional: []string{in.Pattern, in.Path}}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_du",
		Description: "Read-only: report remote disk usage for a path. No state is changed.",
		Annotations: readOnly("Report remote disk usage"),
	}, nil, func(in duInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		intFlag(&f, "max-entries", in.MaxEntries)
		return invocation{command: "du", flags: f, positional: []string{in.Path}}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_find",
		Description: "Read-only: locate files by name on the VM. No state is changed.",
		Annotations: readOnly("Find remote files"),
	}, nil, func(in findInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		intFlag(&f, "max-results", in.MaxResults)
		return invocation{command: "find", flags: f, positional: []string{in.Name}}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_logs",
		Description: "Read-only: read the log of a detached run. This tool does not follow the log, so it terminates.",
		Annotations: readOnly("Read a detached run log"),
	}, nil, func(in logsInput) invocation {
		return invocation{command: "logs", positional: []string{in.ID}}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_wait",
		Description: "Read-only: wait for a session to reach kernel, idle or ready state. Polls the existing session; does not allocate.",
		Annotations: readOnly("Wait for session state"),
	}, nil, func(in waitInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		strFlag(&f, "for", ptrStr(in.For))
		floatFlag(&f, "timeout", in.Timeout)
		return invocation{command: "wait", flags: f}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_jobs",
		Description: "Read-only: list detached runs with status, exit code and duration. Starts nothing and holds nothing open.",
		Annotations: readOnly("List detached runs"),
	}, nil, func(noInput) invocation { return invocation{command: "jobs"} })

	register(s, r, &mcp.Tool{
		Name:        "colab_doctor",
		Description: "Read-only local diagnostics: report config, auth, API, update and wire state. This tool never applies fixes, never runs live probes and never edits files.",
		Annotations: readOnly("Run local diagnostics"),
	}, nil, func(in doctorInput) invocation {
		f := newFlags()
		strFlag(&f, "section", ptrStr(in.Section))
		strFlag(&f, "fixtures", ptrStr(in.Fixtures))
		strFlag(&f, "timeout", ptrStr(in.Timeout))
		boolFlag(&f, "json", true)
		return invocation{command: "doctor", flags: f}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_compat",
		Description: "Read-only: compare the local command surface against the embedded snapshot. Uses a local snapshot only; makes no network claim.",
		Annotations: readOnly("Compare CLI surface to snapshot"),
	}, nil, func(compatInput) invocation {
		return invocation{command: "compat", flags: []string{"report", "--json"}}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_ls",
		Description: "Read-only: list remote files in a session directory. Nothing is written on the VM.",
		Annotations: readOnly("List remote files"),
	}, nil, func(in lsInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		inv := invocation{command: "ls", flags: f}
		if p := ptrStr(in.Path); p != "" {
			inv.positional = []string{p}
		}
		return inv
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_budget",
		Description: "Read-only: report an advisory compute-unit budget decision. Never allocates and never computes a price.",
		Annotations: readOnly("Report a budget decision"),
	}, nil, func(in budgetInput) invocation {
		f := newFlags()
		strFlag(&f, "profile", ptrStr(in.Profile))
		strFlag(&f, "profile-name", ptrStr(in.ProfileName))
		if in.MinBalance != nil {
			floatFlag(&f, "min-balance", in.MinBalance)
		} else {
			floatFlag(&f, "max-balance", in.MaxBalance)
		}
		floatFlag(&f, "max-hourly", in.MaxHourly)
		boolFlag(&f, "enforce", in.Enforce)
		boolFlag(&f, "json", true)
		return invocation{command: "budget", flags: f}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_audit",
		Description: "Read-only local security audit: credential storage, file modes and cached security state. No request is issued and no credential value is printed.",
		Annotations: readOnly("Run the local security audit"),
	}, nil, func(auditInput) invocation {
		return invocation{command: "audit", flags: []string{"--json"}}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_state",
		Description: "Read-only: report the local sessions.json schema migration. The MCP surface never applies migrations or rewrites session state.",
		Annotations: readOnly("Report local state schema"),
	}, nil, func(stateInput) invocation {
		return invocation{command: "state", flags: []string{"migrate", "--json", "--dry-run"}}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_log",
		Description: "Read-only: read session event history. This tool never follows the log, so it always terminates.",
		Annotations: readOnly("Read session event history"),
	}, nil, func(in logInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		strFlag(&f, "event-type", ptrStr(in.EventType))
		intFlag(&f, "lines", in.Lines)
		return invocation{command: "log", flags: f}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_bundle_verify",
		Description: "Verify a local provenance manifest. Read-only by default; env=true re-checks the environment in a FRESH billable VM and requires confirm:true.",
		Annotations: mutating("Verify a provenance manifest"),
	}, func(in bundleVerifyInput) error { return in.gate() }, func(in bundleVerifyInput) invocation {
		f := newFlags()
		f = append(f, "verify")
		strFlag(&f, "files-root", ptrStr(in.FilesRoot))
		boolFlag(&f, "env", in.Env)
		return invocation{command: "bundle", flags: f, positional: []string{in.Manifest}}
	})

	// Mutating tools: explicit confirm:true gate, destructiveHint=true.
	// MCP-08 (reviewed, intentionally unchanged): bundle_verify / reap /
	// sync / update are dry-run or read-only BY DEFAULT but can mutate once
	// confirm:true plus an explicit option is given, so DestructiveHint stays
	// true: it means "may perform destructive updates", which is accurate, and
	// clearing it would under-report a tool that can delete session records.
	register(s, r, &mcp.Tool{
		Name:        "colab_reap",
		Description: "Prune stale local session records. DRY-RUN BY DEFAULT (dry_run=true): previews changes without mutation. Setting dry_run=false deletes records and requires confirm:true.",
		Annotations: mutating("Prune stale session records"),
	}, func(in reapInput) error { return requireConfirm("colab_reap", in) }, func(in reapInput) invocation {
		f := newFlags()
		strFlag(&f, "older-than", ptrStr(in.OlderThan))
		if in.DryRun == nil || *in.DryRun {
			boolFlag(&f, "dry-run", true)
		} else if in.Confirm {
			// The CLI refuses a non-dry reap without --yes when stdin is
			// not a TTY (an MCP subprocess never has one). The confirm
			// gate above has passed, so forward --yes — never without it.
			boolFlag(&f, "yes", true)
		}
		boolFlag(&f, "json", true)
		return invocation{command: "reap", flags: f}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_new",
		Description: "BILLABLE: allocate a new Colab runtime (optionally with GPU/TPU or high memory). Requires confirm:true; the new VM changes external state.",
		Annotations: mutating("Allocate a new runtime"),
	}, func(in newInput) error { return requireConfirm("colab_new", in) }, func(in newInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		strFlag(&f, "gpu", ptrStr(in.GPU))
		strFlag(&f, "tpu", ptrStr(in.TPU))
		boolFlag(&f, "high-mem", in.HighMem)
		strFlag(&f, "ttl", ptrStr(in.TTL))
		strFlag(&f, "ttl-action", ptrStr(in.TTLAction))
		strFlag(&f, "wait-capacity", ptrStr(in.WaitCapacity))
		return invocation{command: "new", flags: f}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_exec",
		Description: "MUTATING: execute Python code in a session. Code is passed on stdin, never in argv or shell. Requires confirm:true because it runs code on a remote VM.",
		Annotations: mutating("Execute code on a VM"),
	}, func(in execInput) error {
		if in.Code != "" && ptrStr(in.File) != "" {
			return errors.New("code and file are mutually exclusive")
		}
		// MCP-08: an invocation with nothing to run submitted an empty
		// cell to the VM after the user had confirmed a "mutation".
		if strings.TrimSpace(in.Code) == "" && ptrStr(in.File) == "" {
			return errors.New("code or file is required")
		}
		if ptrStr(in.Cell) != "" && ptrStr(in.File) == "" {
			return errors.New("cell selector requires file to be a .ipynb notebook")
		}
		return requireConfirm("colab_exec", in)
	}, func(in execInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		strFlag(&f, "file", ptrStr(in.File))
		strFlag(&f, "cell", ptrStr(in.Cell))
		floatFlag(&f, "timeout", in.Timeout)
		arrayFlag(&f, "env", in.Env)
		arrayFlag(&f, "secret", in.Secret)
		arrayFlag(&f, "env-file", in.EnvFile)
		boolFlag(&f, "json", true)
		return invocation{command: "exec", flags: f, stdin: in.Code}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_run",
		Description: "BILLABLE: run a local Python script on a fresh VM, then release it unless keep is set. Requires confirm:true; all flags precede the script path so no user string is forwarded as a flag.",
		Annotations: mutating("Run a script on a fresh runtime"),
	}, func(in runInput) error {
		if strings.TrimSpace(in.Script) == "" {
			return errors.New("script is required")
		}
		return requireConfirm("colab_run", in)
	}, func(in runInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		strFlag(&f, "gpu", ptrStr(in.GPU))
		strFlag(&f, "tpu", ptrStr(in.TPU))
		boolFlag(&f, "high-mem", in.HighMem)
		boolFlag(&f, "keep", in.Keep)
		floatFlag(&f, "timeout", in.Timeout)
		arrayFlag(&f, "env", in.Env)
		arrayFlag(&f, "param", in.Param)
		strFlag(&f, "params-file", ptrStr(in.ParamsFile))
		strFlag(&f, "lockfile", ptrStr(in.Lockfile))
		boolFlag(&f, "bundle", in.Bundle)
		strFlag(&f, "out", ptrStr(in.Out))
		floatFlag(&f, "max-cu", in.MaxCU)
		boolFlag(&f, "enforce", in.Enforce)
		arrayFlag(&f, "secret", in.Secret)
		arrayFlag(&f, "env-file", in.EnvFile)
		boolFlag(&f, "json", true)
		return invocation{command: "run", flags: f, positional: []string{in.Script}}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_stop",
		Description: "DESTRUCTIVE: release a runtime and discard its state, or all sessions when all is set. Requires confirm:true; this cannot be undone.",
		Annotations: mutating("Release a runtime"),
	}, func(in stopInput) error { return requireConfirm("colab_stop", in) }, func(in stopInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		boolFlag(&f, "all", in.All)
		// `stop --all` prompts unless --yes is set and refuses on a
		// non-TTY stdin; a single-session stop has no such gate. Forward
		// --yes only when all+confirm (the gate above guarantees confirm).
		boolFlag(&f, "yes", in.All && in.Confirm)
		boolFlag(&f, "verify", in.Verify)
		return invocation{command: "stop", flags: f}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_fetch",
		Description: "MUTATING: download an HTTPS URL onto the VM, optionally verifying a SHA-256 digest. Requires confirm:true because it writes remote state.",
		Annotations: mutating("Download a file onto the VM"),
	}, func(in fetchInput) error { return requireConfirm("colab_fetch", in) }, func(in fetchInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		strFlag(&f, "sha256", ptrStr(in.SHA256))
		floatFlag(&f, "timeout", in.Timeout)
		pos := []string{in.URL}
		if in.Dest != nil {
			pos = append(pos, *in.Dest)
		}
		return invocation{command: "fetch", flags: f, positional: pos}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_resume",
		Description: "MUTATING: resume an interrupted execution in a session, recovering its output without resubmitting code. Requires confirm:true.",
		Annotations: mutating("Resume an interrupted execution"),
	}, func(in resumeInput) error { return requireConfirm("colab_resume", in) }, func(in resumeInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		floatFlag(&f, "timeout", in.Timeout)
		return invocation{command: "resume", flags: f}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_upload",
		Description: "MUTATING: upload a local file or directory to a session. Requires confirm:true because it writes remote state.",
		Annotations: mutating("Upload a local path"),
	}, func(in uploadInput) error { return requireConfirm("colab_upload", in) }, func(in uploadInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		boolFlag(&f, "recursive", in.Recursive)
		return invocation{command: "upload", flags: f, positional: []string{in.Local, in.Remote}}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_download",
		Description: "MUTATING: download a remote file or directory to the local machine. Requires confirm:true because it writes local state.",
		Annotations: mutating("Download a remote path"),
	}, func(in downloadInput) error { return requireConfirm("colab_download", in) }, func(in downloadInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		boolFlag(&f, "recursive", in.Recursive)
		return invocation{command: "download", flags: f, positional: []string{in.Remote, in.Local}}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_rm",
		Description: "DESTRUCTIVE: remove a remote file. Requires confirm:true; this cannot be undone.",
		Annotations: mutating("Remove a remote file"),
	}, func(in rmInput) error { return requireConfirm("colab_rm", in) }, func(in rmInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		return invocation{command: "rm", flags: f, positional: []string{in.Path}}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_restart_kernel",
		Description: "DESTRUCTIVE: restart a session's Jupyter kernel, discarding in-memory state. Requires confirm:true.",
		Annotations: mutating("Restart a kernel"),
	}, func(in restartKernelInput) error { return requireConfirm("colab_restart_kernel", in) }, func(in restartKernelInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		return invocation{command: "restart-kernel", flags: f}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_env_freeze",
		Description: "MUTATING: probe a session's Python environment and write a deterministic local lockfile. Requires confirm:true because a local file is written.",
		Annotations: mutating("Freeze a session environment"),
	}, func(in envFreezeInput) error { return requireConfirm("colab_env_freeze", in) }, func(in envFreezeInput) invocation {
		f := newFlags()
		f = append(f, "freeze")
		strFlag(&f, "session", ptrStr(in.Session))
		strFlag(&f, "out", in.Out)
		return invocation{command: "env", flags: f}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_attach",
		Description: "MUTATING: adopt browser-created runtimes as local sessions without allocating. Requires confirm:true because local session state changes.",
		Annotations: mutating("Attach browser runtimes"),
	}, func(in attachInput) error { return requireConfirm("colab_attach", in) }, func(in attachInput) invocation {
		f := newFlags()
		strFlag(&f, "runtime", ptrStr(in.Runtime))
		strFlag(&f, "session", ptrStr(in.Session))
		boolFlag(&f, "all", in.All)
		boolFlag(&f, "refresh", in.Refresh)
		return invocation{command: "attach", flags: f}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_sync",
		Description: "Sync a local directory with a VM directory. DRY-RUN BY DEFAULT: previews the plan without writing. Setting apply=true performs the sync and requires confirm:true.",
		Annotations: mutating("Sync directories"),
	}, func(in syncInput) error { return in.gate() }, func(in syncInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		strFlag(&f, "direction", ptrStr(in.Direction))
		if in.Apply {
			boolFlag(&f, "apply", true)
		} else {
			boolFlag(&f, "dry-run", true)
		}
		boolFlag(&f, "delete", in.Delete)
		return invocation{command: "sync", flags: f, positional: []string{in.Local, in.Remote}}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_install",
		Description: "MUTATING: install Python packages (or a requirements file) on a session's VM. Requires confirm:true because the remote environment changes.",
		Annotations: mutating("Install Python packages"),
	}, func(in installInput) error { return requireConfirm("colab_install", in) }, func(in installInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		strFlag(&f, "requirement", ptrStr(in.Requirement))
		return invocation{command: "install", flags: f, positional: in.Packages}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_drivemount",
		Description: "MUTATING: mount Google Drive in a session, optionally waiting for browser consent. Requires confirm:true because remote state changes.",
		Annotations: mutating("Mount Google Drive"),
	}, func(in drivemountInput) error { return requireConfirm("colab_drivemount", in) }, func(in drivemountInput) invocation {
		f := newFlags()
		strFlag(&f, "session", ptrStr(in.Session))
		boolFlag(&f, "wait-for-consent", in.WaitForConsent)
		// Without --wait-for-consent the CLI waits for Enter after browser
		// consent unless --yes is set; an MCP subprocess cannot answer
		// that prompt, so forward --yes on confirm (browser consent
		// itself remains human-only; --yes never bypasses it).
		boolFlag(&f, "yes", in.Confirm && !in.WaitForConsent)
		inv := invocation{command: "drivemount", flags: f}
		if p := ptrStr(in.Path); p != "" {
			inv.positional = []string{p}
		}
		return inv
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_detach",
		Description: "BILLABLE: submit a detached run on a fresh VM that survives the CLI process. Requires confirm:true; observe it with colab_jobs and colab_logs.",
		Annotations: mutating("Submit a detached run"),
	}, func(in detachInput) error {
		if strings.TrimSpace(in.Script) == "" {
			return errors.New("script is required")
		}
		return requireConfirm("colab_detach", in)
	}, func(in detachInput) invocation {
		f := newFlags()
		f = append(f, "--detach")
		strFlag(&f, "session", ptrStr(in.Session))
		strFlag(&f, "gpu", ptrStr(in.GPU))
		strFlag(&f, "tpu", ptrStr(in.TPU))
		boolFlag(&f, "high-mem", in.HighMem)
		strFlag(&f, "ttl", ptrStr(in.TTL))
		arrayFlag(&f, "env", in.Env)
		// MCP-02: no --json here. `golab run --detach` rejects it
		// (internal/cli/tier3_register.go) and the detached path already
		// reports the run id through the agentout writer that the global
		// --output json installs.
		return invocation{command: "run", flags: f, positional: []string{in.Script}}
	})

	register(s, r, &mcp.Tool{
		Name:        "colab_bundle_record",
		Description: "MUTATING (local only): write a deterministic provenance manifest for local inputs. Requires confirm:true because a local file is written; no VM is allocated.",
		Annotations: mutating("Record a provenance manifest"),
	}, func(in bundleRecordInput) error { return requireConfirm("colab_bundle_record", in) }, func(in bundleRecordInput) invocation {
		f := newFlags()
		f = append(f, "record")
		strFlag(&f, "out", in.Out)
		strFlag(&f, "root", ptrStr(in.Root))
		arrayFlag(&f, "file", in.Files)
		arrayFlag(&f, "env", in.Env)
		strFlag(&f, "accelerator", ptrStr(in.Accelerator))
		strFlag(&f, "variant", ptrStr(in.Variant))
		strFlag(&f, "shape", ptrStr(in.Shape))
		return invocation{command: "bundle", flags: f}
	})

	// Update (check is read-only; install is gated and mutates the local binary).
	register(s, r, &mcp.Tool{
		Name:        "colab_update",
		Description: "Check for a newer signed golab release (action=check, read-only) or verify and install it in place (action=install). Install is gated: requires confirm:true. Never accepts or handles tokens.",
		Annotations: mutating("Check or install a golab update"),
	}, func(in updateInput) error { return in.gate() }, func(in updateInput) invocation {
		f := newFlags()
		if strings.EqualFold(in.Action, "install") {
			boolFlag(&f, "install", true)
			boolFlag(&f, "yes", true)
		}
		return invocation{command: "update", flags: f}
	})

	// Install tools operate on local config/skill directories only; no subprocess
	// is spawned. They are gated because a write changes agent configuration.
	registerDirect(s, &mcp.Tool{
		Name:        "colab_install_mcp",
		Description: "Install the golab MCP server config for one or more AI agents (opencode, claude-code, cursor, gemini, codex, vscode, or all). dry_run defaults to true (preview only); mode=manual returns the exact snippet and writes nothing. Setting dry_run:false in auto mode writes config files and requires confirm:true. Never stores credentials; env is always empty.",
		Annotations: mutating("Install MCP client configuration"),
	}, func(in installMCPInput) error { return in.gate() }, func(ctx context.Context, in installMCPInput) (agentinstall.Result, error) {
		_ = ctx // local filesystem only; no network and no long-running work
		inst, err := cfg.installerFor()
		if err != nil {
			return agentinstall.Result{}, err
		}
		return inst.InstallMCP(agentinstall.MCPRequest{
			Agents:    in.Agents,
			Transport: in.Transport,
			Addr:      in.Addr,
			GolabBin:  in.GolabBin,
			Mode:      in.Mode,
			DryRun:    in.DryRun,
		})
	})

	registerDirect(s, &mcp.Tool{
		Name:        "colab_install_skills",
		Description: "Install the two portable golab Agent Skills into the unified dir, a specific agent dir, the project dir, or all targets. Only the known colab-mcp and golab-operations trees are copied; traversal and unknown targets are rejected. dry_run defaults to true (preview only); setting dry_run:false copies files and requires confirm:true.",
		Annotations: mutating("Install portable Agent Skills"),
	}, func(in installSkillsInput) error { return in.gate() }, func(ctx context.Context, in installSkillsInput) (agentinstall.Result, error) {
		_ = ctx // local filesystem only; no network and no long-running work
		inst, err := cfg.installerFor()
		if err != nil {
			return agentinstall.Result{}, err
		}
		return inst.InstallSkills(agentinstall.SkillsRequest{Targets: in.Targets, DryRun: in.DryRun})
	})

	registerNBTools(s)
}

// registerDirect registers a tool whose handler operates locally (no golab
// subprocess), sharing the same gate/schema/error conventions as register.
func registerDirect[In any, Out any](s *mcp.Server, tool *mcp.Tool, gate func(In) error, run func(context.Context, In) (Out, error)) {
	applyEnumConstraints(tool, reflect.TypeFor[In]())
	mcp.AddTool(s, tool, func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		if gate != nil {
			if err := gate(in); err != nil {
				var zero Out
				return nil, zero, err
			}
		}
		out, err := run(ctx, in)
		return nil, out, err
	})
}

// toolEnums lists JSON-Schema enum constraints for tool inputs whose value
// domain is closed. The CLI still validates at runtime; publishing the enum
// lets MCP clients offer valid choices and reject typos before a subprocess
// is ever started.
var toolEnums = map[string]map[string][]any{
	"colab_new": {
		"gpu":        {"T4", "L4", "G4", "H100", "A100"},
		"tpu":        {"V5E1", "V6E1"},
		"ttl_action": {"warn", "stop"},
	},
	"colab_wait": {
		"for": {"kernel", "idle", "ready"},
	},
	"colab_update": {
		"action": {"", "check", "install"},
	},
	"colab_install_mcp": {
		"mode":      {"", "auto", "manual"},
		"transport": {"", "stdio", "http"},
	},
	"colab_sync": {
		"direction": {"up", "down", "both"},
	},
	"colab_run": {
		"gpu": {"T4", "L4", "G4", "H100", "A100"},
		"tpu": {"V5E1", "V6E1"},
	},
	"colab_detach": {
		"gpu":        {"T4", "L4", "G4", "H100", "A100"},
		"tpu":        {"V5E1", "V6E1"},
		"ttl_action": {"warn", "stop"},
	},
}

// applyEnumConstraints installs a pre-inferred input schema with enum values
// merged in. The SDK would otherwise infer an identical schema without the
// closed value domains.
func applyEnumConstraints(tool *mcp.Tool, t reflect.Type) {
	enums, ok := toolEnums[tool.Name]
	if !ok || tool.InputSchema != nil {
		return
	}
	schema, err := jsonschema.ForType(t, &jsonschema.ForOptions{})
	if err != nil || schema == nil {
		return // the SDK falls back to its own inference
	}
	for name, values := range enums {
		if schema.Properties == nil {
			continue
		}
		if p := schema.Properties[name]; p != nil {
			p.Enum = values
		}
	}
	tool.InputSchema = schema
}

// register wires a typed handler: input validation and schema inference are
// performed by the official SDK, confirm gating by us, and errors are returned
// as tool errors so the SDK sets isError with a redacted message.
func register[In any](s *mcp.Server, r *Runner, tool *mcp.Tool, gate func(In) error, build func(In) invocation) {
	applyEnumConstraints(tool, reflect.TypeFor[In]())
	mcp.AddTool(s, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, ToolOutput, error) {
		if gate != nil {
			if err := gate(in); err != nil {
				return nil, ToolOutput{}, err
			}
		}
		// Streamed progress only when the client supplied a progressToken:
		// the runner then uses --output ndjson line-by-line and each event
		// becomes a notifications/progress. Without a token the buffered
		// --output json path is preserved exactly.
		var progress func(string)
		if req != nil && req.Params != nil && req.Session != nil {
			if token := req.Params.GetProgressToken(); token != nil {
				var n atomic.Int64
				progress = func(text string) {
					_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
						ProgressToken: token,
						Message:       truncate(text, 256),
						Progress:      float64(n.Add(1)),
					})
				}
			}
		}
		out, err := r.RunWithProgress(ctx, tool.Name, build(in), progress)
		if err != nil {
			var ae *AgentError
			if errors.As(err, &ae) {
				// A CLI error event is a real tool failure, but the events that
				// preceded it are diagnostics the agent needs. Return an
				// isError result that keeps both the message and the partial
				// output instead of discarding them as "malformed output".
				// SDK v1.9 deliberately skips the typed Out -> StructuredContent
				// conversion for IsError results, so set it explicitly here:
				// the SDK leaves a handler-supplied StructuredContent intact.
				res := &mcp.CallToolResult{IsError: true}
				res.Content = append(res.Content, &mcp.TextContent{Text: ae.Error()})
				if b, mErr := json.Marshal(out); mErr == nil {
					res.StructuredContent = json.RawMessage(b)
				}
				if out.Output != "" {
					res.Content = append(res.Content, &mcp.TextContent{Text: out.Output})
				}
				return res, out, nil
			}
		}
		return nil, out, err
	})
}

func readOnly(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true, DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(false)}
}

func mutating(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: false, DestructiveHint: boolPtr(true), OpenWorldHint: boolPtr(true)}
}

func boolPtr(v bool) *bool { return &v }

func ptrStr(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func newFlags() []string { return make([]string, 0, 8) }

// Flag values use the --flag=value form so a value beginning with '-' cannot
// be parsed as another flag, and user strings remain a single argv element.
func strFlag(dst *[]string, name, value string) {
	if value != "" {
		*dst = append(*dst, "--"+name+"="+value)
	}
}

func boolFlag(dst *[]string, name string, value bool) {
	if value {
		*dst = append(*dst, "--"+name)
	}
}

func floatFlag(dst *[]string, name string, value *float64) {
	if value != nil {
		*dst = append(*dst, fmt.Sprintf("--%s=%g", name, *value))
	}
}

func intFlag(dst *[]string, name string, value *int) {
	if value != nil {
		*dst = append(*dst, fmt.Sprintf("--%s=%d", name, *value))
	}
}

func arrayFlag(dst *[]string, name string, values []string) {
	for _, v := range values {
		*dst = append(*dst, "--"+name+"="+v)
	}
}
