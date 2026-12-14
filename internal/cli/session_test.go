package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/20Youssef10/golab/internal/colabapi"
	"github.com/20Youssef10/golab/internal/history"
	"github.com/20Youssef10/golab/internal/state"
	"github.com/20Youssef10/golab/internal/testutil/fakecolab"
	"github.com/20Youssef10/golab/internal/testutil/fakekernel"
)

// Ports upstream tests/test_cli.py::test_cli_new_tpu and
// tests/test_runtime_options.py::test_resolve_tpu.
func TestNewTPU(t *testing.T) {
	h := newHarness(t)
	if code := h.run(t, "", "new", "-s", "my-session", "--tpu", "v5e1"); code != 0 {
		t.Fatalf("exit = %d; stderr=%q", code, h.stderr.String())
	}
	s, err := h.deps.Store.Get("my-session")
	if err != nil {
		t.Fatal(err)
	}
	if s.Variant != "TPU" || s.Accelerator != "V5E1" {
		t.Fatalf("session = %+v", s)
	}
	if s.TokenExpiresAt == nil || time.Until(*s.TokenExpiresAt) < 55*time.Minute {
		t.Fatalf("expiry = %v", s.TokenExpiresAt)
	}
	if strings.Contains(h.stdout.String(), "Creating session") {
		t.Fatalf("chatter leaked to stdout: %q", h.stdout.String())
	}
	for _, want := range []string{"[colab] Creating session 'my-session'...", "[colab] Session READY."} {
		if !strings.Contains(h.stderr.String(), want) {
			t.Fatalf("stderr missing %q: %q", want, h.stderr.String())
		}
	}
}

// Ports upstream tests/test_cli.py::test_cli_new_gpu_variants and
// tests/test_runtime_options.py::test_resolve_gpu_is_case_insensitive.
func TestNewGPUCaseInsensitive(t *testing.T) {
	for _, tc := range []struct{ flag, want string }{
		{"H100", "H100"}, {"l4", "L4"}, {"t4", "T4"}, {"g4", "G4"}, {"a100", "A100"},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			h := newHarness(t)
			if code := h.run(t, "", "new", "-s", "s", "--gpu", tc.flag); code != 0 {
				t.Fatalf("exit = %d; stderr=%q", code, h.stderr.String())
			}
			s, _ := h.deps.Store.Get("s")
			if s.Accelerator != tc.want || s.Variant != "GPU" {
				t.Fatalf("accelerator = %q variant = %q", s.Accelerator, s.Variant)
			}
		})
	}
}

// Ports upstream tests/test_cli.py::test_cli_new_rejects_unknown_gpu and
// tests/test_runtime_options.py::test_unknown_gpu_is_rejected.
func TestNewRejectsUnknownGPU(t *testing.T) {
	for _, flag := range []string{"A10O", "foo", "V100", "t4x"} {
		t.Run(flag, func(t *testing.T) {
			h := newHarness(t)
			code := h.run(t, "", "new", "-s", "s", "--gpu", flag)
			if code != 2 {
				t.Fatalf("exit = %d, want 2; stderr=%q", code, h.stderr.String())
			}
			if !strings.Contains(h.stderr.String(), "unsupported value") || !strings.Contains(h.stderr.String(), flag) || !strings.Contains(h.stderr.String(), "--gpu") {
				t.Fatalf("stderr = %q", h.stderr.String())
			}
			if len(h.ctrl.Requests()) != 0 {
				t.Fatalf("network call made despite invalid flag: %+v", h.ctrl.Requests())
			}
			if _, err := h.deps.Store.Get("s"); err == nil {
				t.Fatal("session persisted despite invalid flag")
			}
		})
	}
}

// Ports upstream tests/test_cli.py::test_cli_new_rejects_unknown_tpu.
func TestNewRejectsUnknownTPU(t *testing.T) {
	h := newHarness(t)
	code := h.run(t, "", "new", "-s", "s", "--tpu", "v4")
	if code != 2 || !strings.Contains(h.stderr.String(), "--tpu") {
		t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
	}
}

// Ports docs/05: --tpu silently wins when both flags are supplied.
func TestNewTPUSilentlyWins(t *testing.T) {
	h := newHarness(t)
	if code := h.run(t, "", "new", "-s", "s", "--gpu", "t4", "--tpu", "v5e1"); code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
	}
	s, _ := h.deps.Store.Get("s")
	if s.Variant != "TPU" || s.Accelerator != "V5E1" {
		t.Fatalf("session = %+v", s)
	}
	if strings.Contains(h.stderr.String(), "both") || strings.Contains(h.stderr.String(), "conflict") {
		t.Fatalf("unexpected conflict warning: %q", h.stderr.String())
	}
}

// Ports upstream tests/test_cli.py::test_cli_new_no_name and
// test_cli_new_default_is_cpu.
func TestNewDefaultNameAndCPU(t *testing.T) {
	h := newHarness(t)
	if code := h.run(t, "", "new"); code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
	}
	sessions, err := h.deps.Store.List()
	if err != nil || len(sessions) != 1 {
		t.Fatalf("store = %v, %v", sessions, err)
	}
	for name, s := range sessions {
		if len(name) != 6 || strings.Trim(name, "0123456789abcdef") != "" {
			t.Fatalf("name = %q", name)
		}
		if s.Variant != "DEFAULT" || s.Accelerator != "NONE" {
			t.Fatalf("session = %+v", s)
		}
	}
	for _, r := range h.ctrl.Requests() {
		if r.Path == "/tun/m/assign" {
			if got := r.Query.Get("accelerator"); got != "NONE" {
				t.Fatalf("accelerator query = %q", got)
			}
			if got := r.Query.Get("variant"); got != "DEFAULT" {
				t.Fatalf("variant query = %q", got)
			}
		}
	}
}

// Ports upstream tests/test_cli.py::test_cli_new_high_mem and the
// --high-mem-only notice in commands/session.py::new.
func TestNewHighMem(t *testing.T) {
	t.Run("supported", func(t *testing.T) {
		h := newHarness(t)
		if code := h.run(t, "", "new", "-s", "hm", "--gpu", "a100", "--high-mem"); code != 0 {
			t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
		}
		s, _ := h.deps.Store.Get("hm")
		if s.MachineShape != "HIGH_RAM" {
			t.Fatalf("shape = %q", s.MachineShape)
		}
		if strings.Contains(h.stderr.String(), "ignored") {
			t.Fatalf("unexpected notice: %q", h.stderr.String())
		}
		for _, r := range h.ctrl.Requests() {
			if r.Path == "/tun/m/assign" && r.Method == http.MethodGet {
				if got := r.Query.Get("shape"); got != "hm" {
					t.Fatalf("shape query = %q", got)
				}
			}
		}
	})
	t.Run("ignored for L4", func(t *testing.T) {
		h := newHarness(t)
		if code := h.run(t, "", "new", "-s", "l4", "--gpu", "l4", "--high-mem"); code != 0 {
			t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
		}
		s, _ := h.deps.Store.Get("l4")
		if s.MachineShape != "STANDARD" {
			t.Fatalf("shape = %q", s.MachineShape)
		}
		if !strings.Contains(h.stderr.String(), "--high-mem ignored") {
			t.Fatalf("missing notice: %q", h.stderr.String())
		}
	})
}

// Ports upstream tests/test_cli.py::test_cli_new_412_with_gpu_shows_friendly_error,
// test_cli_new_400_with_gpu_shows_friendly_error and
// test_cli_new_400_without_accelerator_propagates.
func TestNewFriendlyAllocationErrors(t *testing.T) {
	t.Run("412", func(t *testing.T) {
		h := newHarness(t)
		h.ctrl.SetFault(fakecolab.Fault{Method: http.MethodPost, PathContains: "/assign", Status: http.StatusPreconditionFailed})
		code := h.run(t, "", "new", "--gpu", "T4")
		if code != 1 {
			t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
		}
		if !strings.Contains(strings.ToLower(h.stderr.String()), "precondition") {
			t.Fatalf("stderr = %q", h.stderr.String())
		}
		if _, err := h.deps.Store.Get(""); err != nil {
			_ = err
		}
		sessions, _ := h.deps.Store.List()
		if len(sessions) != 0 {
			t.Fatalf("partial state saved: %v", sessions)
		}
	})
	t.Run("400 with accelerator", func(t *testing.T) {
		h := newHarness(t)
		h.ctrl.SetFault(fakecolab.Fault{Method: http.MethodPost, PathContains: "/assign", Status: http.StatusBadRequest})
		code := h.run(t, "", "new", "--gpu", "A100")
		if code != 1 || !strings.Contains(h.stderr.String(), "A100") || !strings.Contains(strings.ToLower(h.stderr.String()), "quota") {
			t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
		}
	})
	t.Run("400 without accelerator propagates", func(t *testing.T) {
		h := newHarness(t)
		h.ctrl.SetFault(fakecolab.Fault{Method: http.MethodPost, PathContains: "/assign", Status: http.StatusBadRequest})
		code := h.run(t, "", "new")
		if code == 0 || strings.Contains(strings.ToLower(h.stderr.String()), "quota") {
			t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
		}
	})
}

// Ports upstream tests/test_cli.py::test_cli_sessions_unified_format,
// test_cli_sessions_orphaned_assignment_marked and
// test_cli_sessions_no_assignments.
func TestSessions(t *testing.T) {
	t.Run("format", func(t *testing.T) {
		h := newHarness(t)
		s := h.assignAndStore(t, "s1", colabapi.AssignRequest{
			Variant: colabapi.VariantGPU, Accelerator: colabapi.AccelT4,
		})
		if code := h.run(t, "", "sessions"); code != 0 {
			t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
		}
		want := "[s1] " + s.Endpoint + " | Hardware: T4 | Shape: Standard | Variant: GPU"
		if !strings.Contains(h.stdout.String(), want) {
			t.Fatalf("stdout = %q; want %q", h.stdout.String(), want)
		}
	})
	t.Run("orphan and hardware labels", func(t *testing.T) {
		h := newHarness(t)
		assignment, err := h.client.Assign(context.Background(), colabapi.AssignRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if code := h.run(t, "", "sessions"); code != 0 {
			t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
		}
		want := "[?] " + assignment.Endpoint + " | Hardware: CPU | Shape: Standard | Variant: DEFAULT"
		if !strings.Contains(h.stdout.String(), want) {
			t.Fatalf("stdout = %q; want %q", h.stdout.String(), want)
		}
	})
	t.Run("no assignments", func(t *testing.T) {
		h := newHarness(t)
		if code := h.run(t, "", "sessions"); code != 0 {
			t.Fatalf("exit=%d", code)
		}
		if !strings.Contains(h.stderr.String(), "No active sessions found on server.") {
			t.Fatalf("stderr = %q", h.stderr.String())
		}
	})
}

// Ports upstream tests/test_cli.py::test_cli_status and
// test_cli_status_running_shows_busy.
func TestStatus(t *testing.T) {
	h := newHarness(t)
	h.assignAndStore(t, "s1", colabapi.AssignRequest{NotebookHash: randomNBH(t)})
	s, err := h.deps.Store.Get("s1")
	if err != nil {
		t.Fatal(err)
	}
	s.Accelerator, s.Variant, s.MachineShape = "NONE", "DEFAULT", "STANDARD"
	s.LastExecution = &state.LastExecution{Kind: "my_notebook.ipynb", Value: ptr("cell_1"), At: "2023-10-27 12:00:00"}
	if err := h.deps.Store.Put(*s); err != nil {
		t.Fatal(err)
	}
	if code := h.run(t, "", "status", "-s", "s1"); code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
	}
	want := "[s1] " + s.Endpoint + " | Hardware: CPU | Shape: Standard | Variant: DEFAULT | Status: IDLE"
	if !strings.Contains(h.stdout.String(), want) {
		t.Fatalf("stdout = %q", h.stdout.String())
	}
	want = "  Last Execution: my_notebook.ipynb | Cell: cell_1 at 2023-10-27 12:00:00"
	if !strings.Contains(h.stdout.String(), want) {
		t.Fatalf("stdout = %q", h.stdout.String())
	}

	s.Running = ptr("exec.py")
	if err := h.deps.Store.Put(*s); err != nil {
		t.Fatal(err)
	}
	h.stdout.Reset()
	h.stderr.Reset()
	if code := h.run(t, "", "status", "-s", "s1"); code != 0 {
		t.Fatalf("exit=%d", code)
	}
	if !strings.Contains(h.stdout.String(), "Status: BUSY (exec.py)") {
		t.Fatalf("stdout = %q", h.stdout.String())
	}

	h.stdout.Reset()
	h.stderr.Reset()
	if code := h.run(t, "", "status", "-s", "missing"); code != 0 {
		t.Fatalf("exit=%d", code)
	}
	if !strings.Contains(h.stderr.String(), "Session 'missing' not found") {
		t.Fatalf("stderr = %q", h.stderr.String())
	}
}

// Ports upstream tests/test_cli.py::test_cli_stop, test_cli_stop_all and
// test_cli_stop_all_no_sessions.
func TestStop(t *testing.T) {
	t.Run("all", func(t *testing.T) {
		h := newHarness(t)
		for _, name := range []string{"s1", "s2"} {
			h.assignAndStore(t, name, colabapi.AssignRequest{
				NotebookHash: randomNBH(t),
			})
		}
		if code := h.run(t, "", "stop", "--all", "--yes"); code != 0 {
			t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
		}
		if !strings.Contains(h.stderr.String(), "Stopped 2 session(s).") {
			t.Fatalf("stderr = %q", h.stderr.String())
		}
		sessions, _ := h.deps.Store.List()
		if len(sessions) != 0 {
			t.Fatalf("sessions remain: %v", sessions)
		}
		assignments, err := h.client.List(context.Background())
		if err != nil || len(assignments) != 0 {
			t.Fatalf("assignments = %v, %v", assignments, err)
		}
	})
	t.Run("all empty", func(t *testing.T) {
		h := newHarness(t)
		if code := h.run(t, "", "stop", "--all", "--yes"); code != 0 {
			t.Fatalf("exit=%d", code)
		}
		if !strings.Contains(h.stderr.String(), "No active sessions.") {
			t.Fatalf("stderr = %q", h.stderr.String())
		}
	})
	t.Run("single", func(t *testing.T) {
		h := newHarness(t)
		s := h.assignAndStore(t, "solo", colabapi.AssignRequest{NotebookHash: randomNBH(t)})
		if code := h.run(t, "", "stop", "-s", "solo"); code != 0 {
			t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
		}
		if !strings.Contains(h.stderr.String(), "Session terminated.") {
			t.Fatalf("stderr = %q", h.stderr.String())
		}
		if _, err := h.deps.Store.Get(s.Name); err == nil {
			t.Fatal("session still present")
		}
	})
}

// CONFIRMED DEFECT §4.15: with neither a TTY nor --yes/COLAB_ASSUME_YES,
// `stop --all` must refuse before unassigning anything. The contract in
// docs/AUDIT-04-surpass.md §A3 and docs/COMPAT.md is exit 2 plus a one-line hint.
func TestStopAllRefusesWithoutTTYOrYes(t *testing.T) {
	t.Setenv("COLAB_ASSUME_YES", "")
	t.Setenv("COLAB_TEST_STDIN_TTY", "0")
	h := newHarness(t)
	s := h.assignAndStore(t, "s1", colabapi.AssignRequest{NotebookHash: randomNBH(t)})

	code := h.run(t, "", "stop", "--all")
	if code != 2 {
		t.Fatalf("exit=%d, want 2; stderr=%q", code, h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "--yes") {
		t.Fatalf("stderr missing --yes hint: %q", h.stderr.String())
	}
	for _, r := range h.ctrl.Requests() {
		if r.Method == http.MethodPost && strings.Contains(r.Path, "/unassign") {
			t.Fatalf("unassign POST despite refusal: %+v", h.ctrl.Requests())
		}
	}
	assignments, err := h.client.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, a := range assignments {
		if a.Endpoint == s.Endpoint {
			found = true
		}
	}
	if !found {
		t.Fatalf("session unassigned despite refusal: %+v", assignments)
	}
	if _, err := h.deps.Store.Get("s1"); err != nil {
		t.Fatalf("local session removed despite refusal: %v", err)
	}
}

// Ports upstream tests/test_cli.py::test_cli_stop_all failure path: a failed
// unassign must not be swallowed or counted as a success. A user must never be
// told everything stopped while a runtime keeps billing.
func TestStopAllReportsFailures(t *testing.T) {
	h := newHarness(t)
	s1 := h.assignAndStore(t, "s1", colabapi.AssignRequest{NotebookHash: randomNBH(t)})
	h.assignAndStore(t, "s2", colabapi.AssignRequest{NotebookHash: randomNBH(t)})
	// Fail the backend unassign for s1 only; s2 still stops cleanly.
	h.ctrl.SetFault(fakecolab.Fault{
		Method:       http.MethodPost,
		PathContains: "/unassign/" + s1.Endpoint,
		Status:       http.StatusBadGateway,
	})
	if code := h.run(t, "", "stop", "--all", "--yes"); code != 1 {
		t.Fatalf("exit=%d, want 1; stderr=%q", code, h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "Failed to stop session 's1'") {
		t.Fatalf("failed session not named in stderr: %q", h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "Stopped 1 session(s).") {
		t.Fatalf("successful-stop count not reported: %q", h.stderr.String())
	}
	if strings.Contains(h.stderr.String(), "Stopped 2 session(s).") {
		t.Fatalf("false success count reported: %q", h.stderr.String())
	}
	// The failed runtime must remain assigned on the server.
	assignments, err := h.client.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, a := range assignments {
		if a.Endpoint == s1.Endpoint {
			found = true
		}
	}
	if !found {
		t.Fatalf("failed session no longer assigned: %+v", assignments)
	}
}

// Ports upstream tests/test_cli.py::test_cli_log_* via the history package's
// exporters; the CLI selects the exporter from the -o suffix.
func TestLog(t *testing.T) {
	h := newHarness(t)
	payload, _ := json.Marshal(map[string]any{"code": "print('hi')", "outputs": []any{map[string]any{"text": "hi\n"}}})
	h.addHistory(t, "s1", history.Event{EventType: history.EventExecution, Payload: payload})
	if code := h.run(t, "", "log", "-s", "s1"); code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
	}
	if !strings.Contains(h.stdout.String(), "EXEC: print('hi')...") {
		t.Fatalf("stdout = %q", h.stdout.String())
	}

	out := filepath.Join(t.TempDir(), "history.md")
	h.stdout.Reset()
	h.stderr.Reset()
	if code := h.run(t, "", "log", "-s", "s1", "-o", out); code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
	}
	b, err := os.ReadFile(out)
	if err != nil || !strings.Contains(string(b), "print('hi')") {
		t.Fatalf("export = %q, %v", b, err)
	}
}

// Ports upstream enhancement #47 and tests/test_cli.py::test_cli_status:
// `status` must report the shape the server actually assigned, not the stale
// locally recorded (requested) shape. The overlay is display-only.
func TestStatusOverlaysServerShape(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"named", []string{"status", "-s", "s1"}},
		{"all", []string{"status"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.assignAndStore(t, "s1", colabapi.AssignRequest{
				NotebookHash: randomNBH(t),
				Shape:        colabapi.ShapeHighRAM,
			})
			// The server assigned HIGH_RAM; simulate a stale local record of
			// the originally requested STANDARD shape.
			s, err := h.deps.Store.Get("s1")
			if err != nil {
				t.Fatal(err)
			}
			s.MachineShape = "STANDARD"
			if err := h.deps.Store.Put(*s); err != nil {
				t.Fatal(err)
			}

			if code := h.run(t, "", tc.args...); code != 0 {
				t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
			}
			if !strings.Contains(h.stdout.String(), "Shape: High-RAM") {
				t.Fatalf("stdout = %q; want server-assigned Shape: High-RAM", h.stdout.String())
			}
			got, err := h.deps.Store.Get("s1")
			if err != nil {
				t.Fatal(err)
			}
			if got.MachineShape != "STANDARD" {
				t.Fatalf("on-disk shape = %q; want unchanged STANDARD", got.MachineShape)
			}
		})
	}
}

// Ports upstream enhancement #47: `stop --verify` re-reads GET
// /tun/m/assignments after unassigning and fails when the endpoint survives.
func TestStopVerify(t *testing.T) {
	t.Run("gone", func(t *testing.T) {
		h := newHarness(t)
		h.assignAndStore(t, "solo", colabapi.AssignRequest{NotebookHash: randomNBH(t)})
		if code := h.run(t, "", "stop", "-s", "solo", "--verify"); code != 0 {
			t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
		}
		if !strings.Contains(h.stderr.String(), "Session terminated.") {
			t.Fatalf("stderr = %q", h.stderr.String())
		}
		if !strings.Contains(strings.ToLower(h.stderr.String()), "no longer assigned") {
			t.Fatalf("stderr = %q", h.stderr.String())
		}
		var sawList bool
		for _, r := range h.ctrl.Requests() {
			if r.Method == http.MethodGet && r.Path == "/tun/m/assignments" {
				sawList = true
			}
		}
		if !sawList {
			t.Fatalf("no GET /tun/m/assignments after stop: %+v", h.ctrl.Requests())
		}
		if assignments, err := h.client.List(context.Background()); err != nil || len(assignments) != 0 {
			t.Fatalf("assignments = %v, %v", assignments, err)
		}
	})
	t.Run("still present", func(t *testing.T) {
		h := newHarness(t)
		h.assignAndStore(t, "solo", colabapi.AssignRequest{NotebookHash: randomNBH(t)})
		// Let the unassign POST succeed without actually deleting the server
		// assignment, so the verification GET still sees it.
		h.ctrl.SetFault(fakecolab.Fault{
			Method: http.MethodPost, PathContains: "/unassign",
			Status: http.StatusOK, Body: "[]",
		})
		code := h.run(t, "", "stop", "-s", "solo", "--verify")
		if code != 1 {
			t.Fatalf("exit=%d, want 1; stderr=%q", code, h.stderr.String())
		}
		if !strings.Contains(h.stderr.String(), "still assigned") {
			t.Fatalf("stderr = %q", h.stderr.String())
		}
		if _, err := h.deps.Store.Get("solo"); err == nil {
			t.Fatal("local session not removed")
		}
		var sawList bool
		for _, r := range h.ctrl.Requests() {
			if r.Method == http.MethodGet && r.Path == "/tun/m/assignments" {
				sawList = true
			}
		}
		if !sawList {
			t.Fatalf("no GET /tun/m/assignments after stop: %+v", h.ctrl.Requests())
		}
	})
	t.Run("all gone", func(t *testing.T) {
		h := newHarness(t)
		for _, name := range []string{"s1", "s2"} {
			h.assignAndStore(t, name, colabapi.AssignRequest{NotebookHash: randomNBH(t)})
		}
		if code := h.run(t, "", "stop", "--all", "--verify", "--yes"); code != 0 {
			t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
		}
		if !strings.Contains(h.stderr.String(), "Stopped 2 session(s).") ||
			!strings.Contains(h.stderr.String(), "Verified: all 2 session(s) are no longer assigned.") {
			t.Fatalf("stderr = %q", h.stderr.String())
		}
	})
	t.Run("all still present", func(t *testing.T) {
		h := newHarness(t)
		for _, name := range []string{"s1", "s2"} {
			h.assignAndStore(t, name, colabapi.AssignRequest{NotebookHash: randomNBH(t)})
		}
		h.ctrl.SetFault(fakecolab.Fault{
			Method: http.MethodPost, PathContains: "/unassign",
			Status: http.StatusOK, Body: "[]", Times: -1,
		})
		if code := h.run(t, "", "stop", "--all", "--verify", "--yes"); code != 1 ||
			!strings.Contains(h.stderr.String(), "still assigned") {
			t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
		}
	})
}

func ptr(s string) *string { return &s }

func randomNBH(t *testing.T) colabapi.NotebookHash {
	t.Helper()
	h, err := colabapi.RandomNotebookHash()
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// faultStorePuts injects a store-boundary fault: replacing sessions.json with
// a directory makes state.Store.Put fail before any session can be persisted.
// Call the returned restore func before reading the store again.
func faultStorePuts(t *testing.T, path string) func() {
	t.Helper()
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

// Regression for defect 2.1: Assign has already created a billable VM when
// Store.Put fails. The runtime must be released before the error propagates.
func TestNewStoreWriteFailureUnassignsRuntime(t *testing.T) {
	h := newHarness(t)
	restore := faultStorePuts(t, h.deps.Store.Path())
	t.Cleanup(func() { _ = os.Remove(h.deps.Store.Path()) })

	// Let the compensating unassign report success without deleting the server
	// assignment, so the test can compare the endpoint used with the one Assign
	// actually returned.
	h.ctrl.SetFault(fakecolab.Fault{
		Method: http.MethodPost, PathContains: "/unassign",
		Status: http.StatusOK, Body: "[]",
	})

	opts, err := resolveRuntimeOptions("", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := createSession(context.Background(), h.deps, "leaky", opts); err == nil {
		t.Fatal("createSession succeeded despite store fault")
	} else if !strings.Contains(err.Error(), "sessions.json") {
		t.Fatalf("error does not name the store failure: %v", err)
	}

	assignments, err := h.client.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(assignments) != 1 {
		t.Fatalf("assignments = %+v; want the assigned runtime still present", assignments)
	}
	wantPath := "/tun/m/unassign/" + assignments[0].Endpoint
	var posts int
	for _, r := range h.ctrl.Requests() {
		if r.Method == http.MethodPost && strings.HasPrefix(r.Path, "/tun/m/unassign/") {
			posts++
			if r.Path != wantPath {
				t.Fatalf("unassign path = %q; want %q", r.Path, wantPath)
			}
		}
	}
	if posts != 1 {
		t.Fatalf("unassign POST count = %d, want 1; requests=%+v", posts, h.ctrl.Requests())
	}

	restore()
	sessions, err := h.deps.Store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 0 {
		t.Fatalf("session left in store: %v", sessions)
	}
}

// The compensating unassign is best effort, but when it also fails the
// returned error must name both failures rather than swallow either one.
func TestNewStoreWriteFailureNamesBothErrors(t *testing.T) {
	h := newHarness(t)
	restore := faultStorePuts(t, h.deps.Store.Path())
	t.Cleanup(func() { _ = os.Remove(h.deps.Store.Path()) })
	h.ctrl.SetFault(fakecolab.Fault{
		Method: http.MethodPost, PathContains: "/unassign",
		Status: http.StatusInternalServerError,
	})

	opts, err := resolveRuntimeOptions("", "", false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = createSession(context.Background(), h.deps, "leaky", opts)
	if err == nil {
		t.Fatal("createSession succeeded despite store fault")
	}
	msg := err.Error()
	if !strings.Contains(msg, "sessions.json") || !strings.Contains(msg, "unassign") {
		t.Fatalf("error must name both store and unassign failures: %v", err)
	}

	restore()
	sessions, err := h.deps.Store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 0 {
		t.Fatalf("session left in store: %v", sessions)
	}
}

// recordingUnassignClient is a stub control-plane client that records the
// context its Unassign was called with.
type recordingUnassignClient struct {
	colabapi.Client
	errAtCall   error
	hasDeadline bool
	until       time.Duration
	endpoint    string
}

func (c *recordingUnassignClient) Unassign(ctx context.Context, endpoint string) error {
	c.endpoint = endpoint
	c.errAtCall = ctx.Err()
	if dl, ok := ctx.Deadline(); ok {
		c.hasDeadline = true
		c.until = time.Until(dl)
	}
	return nil
}

// The compensating unassign helper must hand the client a fresh,
// deadline-bounded context (never the caller's possibly-cancelled one).
func TestCompensatingUnassignUsesFreshBoundedContext(t *testing.T) {
	stub := &recordingUnassignClient{}
	if err := compensatingUnassign(stub, "endpoint-x"); err != nil {
		t.Fatal(err)
	}
	if stub.endpoint != "endpoint-x" {
		t.Fatalf("endpoint = %q, want endpoint-x", stub.endpoint)
	}
	if stub.errAtCall != nil {
		t.Fatalf("unassign ctx already done at call: %v", stub.errAtCall)
	}
	if !stub.hasDeadline {
		t.Fatal("unassign ctx has no deadline; want bounded")
	}
	if stub.until <= 0 || stub.until > compensatingUnassignTimeout {
		t.Fatalf("unassign deadline in %v; want within (0, %v]", stub.until, compensatingUnassignTimeout)
	}
}

// cancelOnUnassignTransport cancels the caller's context the first time a
// request for the compensating unassign is attempted. It mimics a user
// interrupting (SIGINT/SIGTERM) after Assign succeeded but before the
// record write failed: the caller's ctx is dead, so only a fresh
// Background-derived ctx can still release the billable runtime.
type cancelOnUnassignTransport struct {
	base   http.RoundTripper
	cancel context.CancelFunc
	done   bool
}

func (tr *cancelOnUnassignTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !tr.done && strings.Contains(req.URL.Path, "/unassign/") {
		tr.done = true
		tr.cancel()
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
	}
	return tr.base.RoundTrip(req)
}

// B-03 (audit 2026-12-09, WS3 P2-1): when Store.Put fails after Assign has
// created a billable runtime, the compensating unassign must run on a fresh
// bounded Background-derived context — not the caller's, which may already
// be cancelled by a signal. Mirrors the teardown(...) callers in
// run.go/env.go/detach.go, which pass context.Background() for exactly this
// reason. No upstream Python equivalent pins this (upstream has no signal
// context at the allocation site at all).
func TestCreateSessionCompensatingUnassignUsesFreshContext(t *testing.T) {
	h := newHarness(t)
	restore := faultStorePuts(t, h.deps.Store.Path())
	t.Cleanup(func() { _ = os.Remove(h.deps.Store.Path()) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.deps.Auth = fakeAuth{client: &http.Client{Transport: &cancelOnUnassignTransport{
		base: h.ctrl.Client().Transport, cancel: cancel,
	}}}

	// Fault the unassign POST to succeed without deleting, as in
	// TestNewStoreWriteFailureUnassignsRuntime, so the attempt is observable.
	h.ctrl.SetFault(fakecolab.Fault{
		Method: http.MethodPost, PathContains: "/unassign",
		Status: http.StatusOK, Body: "[]",
	})

	opts, err := resolveRuntimeOptions("", "", false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = createSession(ctx, h.deps, "leaky", opts)
	if err == nil {
		t.Fatal("createSession succeeded despite store fault")
	}
	msg := err.Error()
	if !strings.Contains(msg, "sessions.json") {
		t.Fatalf("error does not name the store failure: %v", err)
	}
	if strings.Contains(msg, "also failed") {
		t.Fatalf("compensating unassign failed on the caller's cancelled ctx: %v", err)
	}
	var posts int
	for _, r := range h.ctrl.Requests() {
		if r.Method == http.MethodPost && strings.HasPrefix(r.Path, "/tun/m/unassign/") {
			posts++
		}
	}
	if posts != 1 {
		t.Fatalf("unassign POST count = %d, want 1 (fresh-ctx compensation); requests=%+v", posts, h.ctrl.Requests())
	}

	restore()
	sessions, err := h.deps.Store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 0 {
		t.Fatalf("session left in store: %v", sessions)
	}
}

// Opt-in --mount-drive for `new`: after the session is created and READY is
// printed, the drivemount core runs with consent polling (no Enter prompt,
// no stdin reads), and the persisted session is unaffected. Mirrors
// TestDriveMountWaitForConsentSkipsStdin's fake propagation script.
func TestNewMountDriveSuccess(t *testing.T) {
	t.Setenv("COLAB_ASSUME_YES", "")
	t.Setenv("COLAB_TEST_STDIN_TTY", "0")
	h := newHarness(t)
	installScriptedPropagation(h, &propagationScript{responses: []propResponse{
		{success: false, uri: "https://consent.example/auth"}, // initial dry run
		{success: true}, // later dry runs unused: polling attempts the real Confirm, which the fake answers success
	}})
	driveKernelScript(h, "cm-newmount")

	stdin := &countingStdin{}
	if code := runWithStdin(h, stdin, "new", "-s", "drive", "--mount-drive"); code != 0 {
		t.Fatalf("exit = %d; stderr=%q", code, h.stderr.String())
	}
	if _, err := h.deps.Store.Get("drive"); err != nil {
		t.Fatalf("session not persisted: %v", err)
	}
	execs := h.kernel.Executions()
	if len(execs) != 1 || !strings.Contains(execs[0].Code, `drive.mount("/content/drive", timeout_ms=330000)`) {
		t.Fatalf("mount execution = %+v", execs)
	}
	errOut := h.stderr.String()
	for _, want := range []string{"[colab] Session READY.", "[colab] Mounting Google Drive to '/content/drive' on drive...", "Credentials propagated"} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("stderr missing %q: %q", want, errOut)
		}
	}
	if strings.Index(errOut, "Session READY.") > strings.Index(errOut, "Mounting Google Drive") {
		t.Fatalf("mount ran before creation completed: %q", errOut)
	}
	if strings.Contains(errOut, "Press Enter after you have granted access") {
		t.Fatalf("creation-time mount must poll, not prompt: %q", errOut)
	}
	if got := stdin.count(); got != 0 {
		t.Fatalf("stdin reads = %d; want 0 (polling must not wait for Enter)", got)
	}
}

// A failed creation-time mount warns only: `new` still exits 0 and the
// session stays persisted. The fake kernel answers the mount cell with a
// dead status, so Execute itself fails (not a consent timeout). The
// warning must be redacted.
func TestNewMountDriveFailureWarnsOnly(t *testing.T) {
	h := newHarness(t)
	h.kernel.Script(fakekernel.Status("dead"))

	if code := h.run(t, "", "new", "-s", "drive", "--mount-drive"); code != 0 {
		t.Fatalf("exit = %d; stderr=%q", code, h.stderr.String())
	}
	if _, err := h.deps.Store.Get("drive"); err != nil {
		t.Fatalf("session not persisted after mount failure: %v", err)
	}
	execs := h.kernel.Executions()
	if len(execs) != 1 || !strings.Contains(execs[0].Code, `drive.mount("/content/drive", timeout_ms=330000)`) {
		t.Fatalf("mount execution = %+v", execs)
	}
	errOut := h.stderr.String()
	if !strings.Contains(errOut, "[colab] --mount-drive:") {
		t.Fatalf("stderr lacks the --mount-drive warning: %q", errOut)
	}
	if !strings.Contains(errOut, "[colab] Session READY.") {
		t.Fatalf("stderr lacks READY: %q", errOut)
	}
	for _, leak := range []string{h.kernel.Token(), "fake-proxy-token"} {
		if strings.Contains(errOut, leak) {
			t.Fatalf("warning leaked credential %q: %q", leak, errOut)
		}
	}
}

// A kernel cell error from the mount cell (the live `ValueError: mount
// failed` after drive.mount's own timeout expires) must surface in the
// warn-only creation-time warning, even though Execute itself succeeds:
// `new` still exits 0 and the session stays persisted.
func TestNewMountDriveCellErrorWarnsOnly(t *testing.T) {
	h := newHarness(t)
	h.kernel.Script(
		fakekernel.Error("ValueError", "mount failed", []string{"Traceback (most recent call last):\n", "ValueError: mount failed\n"}),
		fakekernel.Status("idle"),
		fakekernel.Reply("error", map[string]any{"ename": "ValueError", "evalue": "mount failed", "traceback": []string{"ValueError: mount failed\n"}}),
	)

	if code := h.run(t, "", "new", "-s", "drive", "--mount-drive"); code != 0 {
		t.Fatalf("exit = %d; stderr=%q", code, h.stderr.String())
	}
	if _, err := h.deps.Store.Get("drive"); err != nil {
		t.Fatalf("session not persisted after mount cell error: %v", err)
	}
	execs := h.kernel.Executions()
	if len(execs) != 1 || !strings.Contains(execs[0].Code, `drive.mount("/content/drive", timeout_ms=330000)`) {
		t.Fatalf("mount execution = %+v", execs)
	}
	errOut := h.stderr.String()
	if !strings.Contains(errOut, "[colab] --mount-drive:") || !strings.Contains(errOut, "drive.mount failed") {
		t.Fatalf("stderr lacks the cell-error --mount-drive warning: %q", errOut)
	}
	if !strings.Contains(errOut, "drive.mount failed: ValueError: mount failed") {
		t.Fatalf("warning lacks the first cell error (ename/evalue): %q", errOut)
	}
	if !strings.Contains(errOut, "[colab] Session READY.") {
		t.Fatalf("stderr lacks READY: %q", errOut)
	}
}

// A kernel input_request during a polling (creation-time) mount must never
// block on local stdin: runAutomation answers it immediately with an empty
// reply instead of reading a line, so `new --mount-drive` completes with
// zero stdin reads even though the kernel prompted. (Live v1.0.0 hung here
// until the user pressed Enter.) The colab_reply for the dfs_ephemeral
// request still round-trips through the propagation poll.
func TestNewMountDriveInputRequestDoesNotReadStdin(t *testing.T) {
	t.Setenv("COLAB_ASSUME_YES", "")
	t.Setenv("COLAB_TEST_STDIN_TTY", "0")
	h := newHarness(t)
	installScriptedPropagation(h, &propagationScript{responses: []propResponse{
		{success: false, uri: "https://consent.example/auth"}, // initial dry run
		{success: true}, // later dry runs unused: polling attempts the real Confirm, which the fake answers success
	}})
	reply := replyOK()
	reply.Delay = 700 * time.Millisecond
	prompt := fakekernel.InputRequest("")
	prompt.Delay = 50 * time.Millisecond
	h.kernel.Script(
		colabRequest("dfs_ephemeral", "cm-newmount-stdin"),
		prompt,
		statusIdleAfter(500*time.Millisecond),
		reply,
	)

	stdin := &countingStdin{}
	if code := runWithStdin(h, stdin, "new", "-s", "drive", "--mount-drive"); code != 0 {
		t.Fatalf("exit = %d; stderr=%q", code, h.stderr.String())
	}
	if _, err := h.deps.Store.Get("drive"); err != nil {
		t.Fatalf("session not persisted: %v", err)
	}
	if got := stdin.count(); got != 0 {
		t.Fatalf("stdin reads = %d; want 0 (polling mount must never read local stdin)", got)
	}
	if !strings.Contains(h.stderr.String(), "Credentials propagated") {
		t.Fatalf("mount success not reported: %q", h.stderr.String())
	}
	// The input_request must have been answered with an immediate empty
	// input_reply (JSON ""), alongside the dfs_ephemeral colab_reply.
	inputs := waitInputs(t, h, 2)
	emptyReply := false
	for _, in := range inputs {
		if string(in.Value) == `""` {
			emptyReply = true
		}
	}
	if !emptyReply {
		t.Fatalf("no immediate empty input_reply for the kernel input_request: %+v", inputs)
	}
}

// Without the flag, `new` attaches no kernel and executes nothing.
func TestNewWithoutMountDriveDoesNotMount(t *testing.T) {
	h := newHarness(t)
	if code := h.run(t, "", "new", "-s", "plain"); code != 0 {
		t.Fatalf("exit = %d; stderr=%q", code, h.stderr.String())
	}
	if _, err := h.deps.Store.Get("plain"); err != nil {
		t.Fatalf("session not persisted: %v", err)
	}
	if execs := h.kernel.Executions(); len(execs) != 0 {
		t.Fatalf("executions without --mount-drive = %+v, want none", execs)
	}
	if strings.Contains(h.stderr.String(), "Mounting Google Drive") {
		t.Fatalf("mount chatter without --mount-drive: %q", h.stderr.String())
	}
}
