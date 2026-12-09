package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/20Youssef10/golab/internal/bundle"
	"github.com/20Youssef10/golab/internal/version"
)

// TestBundleRecordVerifyRoundTrip exercises record -> verify without a VM or
// network call, including the --files-root re-hash path.
func TestBundleRecordVerifyRoundTrip(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	code := filepath.Join(dir, "train.py")
	if err := os.WriteFile(code, []byte("print(1)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "bundle.json")
	if c := runNewCommand(t, h, "bundle", "record", "--out", out, "--root", dir, "--file", code,
		"--accelerator", "T4", "--env", "SEED=42"); c != 0 {
		t.Fatalf("record exit = %d, stderr = %s", c, h.stderr.String())
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatalf("no bundle file: %v", err)
	}
	if n := len(h.ctrl.Requests()); n != 0 {
		t.Fatalf("bundle record made %d control-plane requests", n)
	}
	if c := runNewCommand(t, h, "bundle", "verify", out, "--files-root", dir); c != 0 {
		t.Fatalf("verify exit = %d, stdout = %s stderr = %s", c, h.stdout.String(), h.stderr.String())
	}
	if err := os.WriteFile(code, []byte("print(2)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := runNewCommand(t, h, "bundle", "verify", out, "--files-root", dir); c != 1 {
		t.Fatalf("verify after change exit = %d, want 1", c)
	}
}

// B-06 (WS4 F-05): `bundle verify --env` allocates a fresh VM, so it must
// consult the budget guard before allocating, like every other allocation
// path. An enforced profile that denies (balance 5 below the reserve floor
// 10) must abort before any /assign request. The upstream Python CLI has
// no equivalent guard; this is a golab-specific safety contract.
func TestBundleVerifyEnvGuardBudgetAbortsBeforeAllocation(t *testing.T) {
	env := &bundle.Environment{
		PythonVersion: "3.11.9", PipFreeze: []string{"numpy==1.26.0"},
		CUDA: "12.1", GPU: "Tesla T4", Accelerator: "T4",
	}
	m, err := bundle.NewRun(bundle.Input{
		Files:       []bundle.File{{Path: "train.py", Content: []byte("print(1)\n")}},
		Env:         map[string]string{"python_version": "3.11.9"},
		Accelerator: "T4", Variant: "DEFAULT", Shape: "STANDARD",
		UpstreamVersion: version.Upstream, GolabVersion: version.Number,
		Environment: env,
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(t.TempDir(), "run.json")
	if err := bundle.Write(context.Background(), manifest, m); err != nil {
		t.Fatal(err)
	}

	profilePath := filepath.Join(t.TempDir(), "golab.yaml")
	profile := "version: 1\nprofiles:\n  default:\n    budget:\n      max_balance: 10\n      enforce: true\n"
	if err := os.WriteFile(profilePath, []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOLAB_BUDGET_FILE", profilePath)
	unsetEnvForTest(t, "GOLAB_BUDGET_PROFILE")

	h := newHarness(t)
	h.ctrl.SetConsumption(5, 0, 0)
	// Queue the probe step so that, without the guard, verification would
	// succeed in a fresh VM: the RED failure is then the missing guard
	// itself (exit 0 with one allocation), not a probe error.
	queueTier4Exec(h, tier4ProbeStep(t, "3.11.9", []string{"numpy==1.26.0"}, "12.1", "Tesla T4"))
	if c := h.run(t, "", "bundle", "verify", "--env", manifest); c != 1 {
		t.Fatalf("verify --env exit = %d, want 1 (budget guard denial); stderr = %s", c, h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "budget") {
		t.Fatalf("stderr = %q, want a budget-guard diagnostic", h.stderr.String())
	}
	for _, r := range h.ctrl.Requests() {
		if r.Method == "POST" && strings.Contains(r.Path, "/assign") {
			t.Fatalf("guard failure still allocated a VM: %s %s", r.Method, r.Path)
		}
	}
	sessions, err := h.deps.Store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 0 {
		t.Fatalf("aborted verify left a session behind: %v", sessions)
	}
}

// TestBundleRejectsSecretEnvCLI makes sure a credential passed through --env
// is rejected before any file is written and is never echoed.
func TestBundleRejectsSecretEnvCLI(t *testing.T) {
	h := newHarness(t)
	out := filepath.Join(t.TempDir(), "bundle.json")
	c := runNewCommand(t, h, "bundle", "record", "--out", out, "--env", "ACCESS_TOKEN=planted-secret-abc123")
	if c != 2 {
		t.Fatalf("exit = %d, want 2; stderr = %s", c, h.stderr.String())
	}
	if strings.Contains(h.stdout.String()+h.stderr.String(), "planted-secret-abc123") {
		t.Fatalf("secret leaked: %s%s", h.stdout.String(), h.stderr.String())
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("bundle file was written despite rejected env")
	}
}
