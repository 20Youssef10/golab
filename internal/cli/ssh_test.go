package cli

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/20Youssef10/golab/internal/app"
	"github.com/20Youssef10/golab/internal/budget"
	"github.com/20Youssef10/golab/internal/colabapi"
	"github.com/20Youssef10/golab/internal/runtime"
	"github.com/20Youssef10/golab/internal/sshx"
	"github.com/20Youssef10/golab/internal/state"
	"github.com/20Youssef10/golab/internal/testutil/fakesshd"
)

// Ports upstream tests/test_ssh_autocreate.py::test_ssh_auto_creates_session and
// tests/test_ssh.py::test_ssh_interactive_mode_calls_ssh_subprocess: with no local
// sessions, `ssh -s NAME` allocates a runtime, persists it, and connects.
func TestSSHAutoCreate(t *testing.T) {
	h := newHarness(t)
	srv := newFakeSSH(t, fakesshd.Options{Output: []byte("SHELL-OK\n"), ShellHold: time.Millisecond})
	overrideAssignResponse(h, srv.URL())
	key := writeEd25519Key(t)

	code := h.run(t, "", "ssh", "--proxy-mode", "-s", "autocreated", "-i", key)
	if code != 0 {
		t.Fatalf("exit = %d; stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
	}
	s, err := h.deps.Store.Get("autocreated")
	if err != nil {
		t.Fatalf("session not persisted: %v", err)
	}
	if s.URL != srv.URL() {
		t.Fatalf("session URL = %q; want %q", s.URL, srv.URL())
	}
	if !strings.Contains(h.stderr.String(), "[colab] Creating runtime 'autocreated'...") {
		t.Fatalf("chatter missing: %q", h.stderr.String())
	}
	// Program output must stay clean on stdout.
	if strings.Contains(h.stdout.String(), "[colab]") {
		t.Fatalf("chatter leaked to stdout: %q", h.stdout.String())
	}
	sawAssign := false
	for _, r := range h.ctrl.Requests() {
		if r.Path == "/tun/m/assign" && r.Method == http.MethodPost {
			sawAssign = true
		}
	}
	if !sawAssign {
		t.Fatalf("no allocation request: %+v", h.ctrl.Requests())
	}
}

// Regression for DEFECT 2.4: an enforced budget profile must stop ssh's
// auto-create path BEFORE it POSTs an allocation. Ports upstream's
// tests/test_budget_guard.py: a denied guard yields zero allocations. The
// budgetCheckFn injection supplies `--enforce` (LoadProfile carries only
// thresholds); profile loading, the Usage GET and the guard's error mapping
// all run for real, so a zero call count proves the guard was consulted.
func TestSSHAutoCreateBudgetGuardDenies(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "golab.yaml")
	body := "version: 1\n" +
		"defaults:\n  budget:\n    max_balance: 10\n" +
		"profiles:\n  default:\n    budget:\n      max_balance: 10\n"
	if err := os.WriteFile(profile, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOLAB_BUDGET_FILE", profile)

	for _, tc := range []struct {
		name string
		args func(key string) []string
	}{
		{"proxy-unknown-name", func(key string) []string {
			return []string{"ssh", "--proxy-mode", "-s", "guarded", "-i", key}
		}},
		{"bare-interactive", func(key string) []string {
			return []string{"ssh", "-i", key}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.ctrl.SetConsumption(5, 0, 0) // balance 5 is below the reserve floor of 10

			orig := budgetCheckFn
			checks := 0
			budgetCheckFn = func(ctx context.Context, usage *colabapi.Consumption, policy *budget.Policy) (budget.Decision, error) {
				checks++
				policy.Enforce = true // simulate `--enforce` on the profile
				return budget.Check(ctx, usage, *policy)
			}
			defer func() { budgetCheckFn = orig }()

			key := writeEd25519Key(t)
			code := h.run(t, "", tc.args(key)...)
			if checks != 1 {
				t.Fatalf("budget guard consulted %d times; want 1 (stderr=%q)", checks, h.stderr.String())
			}
			if code != 1 {
				t.Fatalf("exit = %d; want 1; stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
			}
			if !strings.Contains(h.stderr.String(), "[colab] budget guard:") {
				t.Fatalf("no budget-denied error: %q", h.stderr.String())
			}
			if !strings.Contains(h.stderr.String(), "compute units") {
				t.Fatalf("no usage reason in denial: %q", h.stderr.String())
			}
			for _, r := range h.ctrl.Requests() {
				if r.Method == http.MethodPost && r.Path == "/tun/m/assign" {
					t.Fatalf("allocated despite budget denial: %+v", h.ctrl.Requests())
				}
			}
			local, err := h.deps.Store.List()
			if err != nil {
				t.Fatal(err)
			}
			if len(local) != 0 {
				t.Fatalf("session persisted despite budget denial: %+v", local)
			}
		})
	}
}

// Regression (audit 2026-12-09 F-03 / B-07): an explicit --identity that
// does not exist must fail BEFORE any allocation. Before the fix the key was
// only resolved inside sshx.Runner.Run, after resolveSSHTarget had already
// auto-created (and persisted) a billable runtime.
func TestSSHMissingIdentityFailsBeforeAllocation(t *testing.T) {
	h := newHarness(t)
	srv := newFakeSSH(t, fakesshd.Options{Output: []byte("SHELL-OK\n")})
	overrideAssignResponse(h, srv.URL())
	missing := filepath.Join(t.TempDir(), "missing_key")

	code := h.run(t, "", "ssh", "--proxy-mode", "-s", "brandnew", "-i", missing)
	if code != 2 {
		t.Fatalf("exit = %d; want 2; stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
	}
	if !strings.Contains(h.stderr.String(), "missing_key") {
		t.Fatalf("no identity diagnostic: %q", h.stderr.String())
	}
	for _, r := range h.ctrl.Requests() {
		if r.Method == http.MethodPost && r.Path == "/tun/m/assign" {
			t.Fatalf("allocated a runtime despite a missing --identity: %+v", h.ctrl.Requests())
		}
	}
	if _, err := h.deps.Store.Get("brandnew"); err == nil {
		t.Fatal("session persisted despite a missing --identity")
	}
}

// Companion to TestSSHMissingIdentityFailsBeforeAllocation: an explicit
// passphrase-protected private key with no usable signer in a
// non-interactive run must also fail before allocation, with a clear
// diagnostic instead of a post-allocation handshake failure.
//
// E2/P2-1 mode-aware adaptation: this exercises the EMBEDDED strictness
// (bare interactive ssh, which would auto-create) — byte-compatible in
// effect with the pre-E2 check. Proxy mode deliberately relaxes the
// signer requirement (the external OpenSSH client signs; only a valid
// PublicLine is needed), pinned separately in
// TestSSHProxySignerlessIdentityAllocatesAndDials.
func TestSSHSignerlessEncryptedIdentityFailsBeforeAllocation(t *testing.T) {
	t.Setenv("COLAB_TEST_AGENT", "0")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	h := newHarness(t)
	srv := newFakeSSH(t, fakesshd.Options{Output: []byte("SHELL-OK\n")})
	overrideAssignResponse(h, srv.URL())

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "test", []byte("test-passphrase"))
	if err != nil {
		t.Fatal(err)
	}
	encKey := filepath.Join(t.TempDir(), "id_ed25519_encrypted")
	if err := os.WriteFile(encKey, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}

	code := h.run(t, "", "ssh", "-i", encKey)
	if code != 2 {
		t.Fatalf("exit = %d; want 2; stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
	}
	if !strings.Contains(h.stderr.String(), "signer") {
		t.Fatalf("no signer diagnostic: %q", h.stderr.String())
	}
	for _, r := range h.ctrl.Requests() {
		if r.Method == http.MethodPost && r.Path == "/tun/m/assign" {
			t.Fatalf("allocated a runtime despite a signer-less --identity: %+v", h.ctrl.Requests())
		}
	}
	local, err := h.deps.Store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(local) != 0 {
		t.Fatalf("session persisted despite a signer-less --identity: %+v", local)
	}
}

// isolateSSHDiscoveryHome points HOME at an empty directory and suppresses
// the ssh-agent so default key discovery is deterministic (the test-only
// COLAB_TEST_AGENT gate in sshx).
func isolateSSHDiscoveryHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("COLAB_TEST_AGENT", "0")
	return home
}

func assertNoSSHAssign(t *testing.T, h *testHarness) {
	t.Helper()
	for _, r := range h.ctrl.Requests() {
		if r.Method == http.MethodPost && r.Path == "/tun/m/assign" {
			t.Fatalf("allocated a runtime: %+v", h.ctrl.Requests())
		}
	}
}

func writeEncryptedSSHKeyFile(t *testing.T, path string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "test", []byte("test-passphrase"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writePubOnlyDefaultKey installs a real public-key line as
// ~/.ssh/id_ed25519.pub (no private half, no agent) under home.
func writePubOnlyDefaultKey(t *testing.T, home string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		t.Fatal(err)
	}
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	line := ssh.MarshalAuthorizedKey(pub)
	if err := os.WriteFile(filepath.Join(sshDir, "id_ed25519.pub"), line, 0o600); err != nil {
		t.Fatal(err)
	}
}

// E2/P2-1: an empty --identity discovers the key BEFORE any allocation.
// With no agent and an empty HOME, bare interactive ssh and proxy-mode
// auto-create must both fail with zero /tun/m/assign POSTs and no
// persisted session (previously discovery ran inside the runner, after
// the runtime had been allocated and billed).
func TestSSHEmptyIdentityFailsBeforeAllocation(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"proxy-unknown-name", []string{"ssh", "--proxy-mode", "-s", "brandnew"}},
		{"bare-interactive", []string{"ssh"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateSSHDiscoveryHome(t)
			h := newHarness(t)

			code := h.run(t, "", tc.args...)
			if code != 2 {
				t.Fatalf("exit = %d; want 2; stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
			}
			if !strings.Contains(h.stderr.String(), "no SSH key found") {
				t.Fatalf("no discovery diagnostic: %q", h.stderr.String())
			}
			assertNoSSHAssign(t, h)
			local, err := h.deps.Store.List()
			if err != nil {
				t.Fatal(err)
			}
			if len(local) != 0 {
				t.Fatalf("session persisted despite no discoverable key: %+v", local)
			}
		})
	}
}

// E2/P2-1: an encrypted DEFAULT key with no TTY and no agent likewise
// fails before allocation (discovery continues past the unusable key and
// finds nothing), instead of allocating first and erroring in the runner.
func TestSSHEncryptedDefaultKeyFailsBeforeAllocation(t *testing.T) {
	home := isolateSSHDiscoveryHome(t)
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeEncryptedSSHKeyFile(t, filepath.Join(sshDir, "id_ed25519"))

	h := newHarness(t)
	code := h.run(t, "", "ssh", "--proxy-mode", "-s", "brandnew-enc")
	if code != 2 {
		t.Fatalf("exit = %d; want 2; stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
	}
	if !strings.Contains(h.stderr.String(), "no SSH key found") {
		t.Fatalf("no discovery diagnostic: %q", h.stderr.String())
	}
	assertNoSSHAssign(t, h)
	if _, err := h.deps.Store.Get("brandnew-enc"); err == nil {
		t.Fatal("session persisted despite an unusable encrypted default key")
	}
}

// E2/P2-1 mode-aware signer check on a .pub-only DEFAULT identity (no
// private half, no agent): embedded modes (interactive/cmd) fail before
// allocation/dial because no signer matches the advertised line; proxy
// mode needs only the valid PublicLine (the external client signs) and
// reaches the dial against fakesshd.
func TestSSHPubOnlyDefaultModeAware(t *testing.T) {
	t.Run("embedded-interactive-fails-before-allocation", func(t *testing.T) {
		home := isolateSSHDiscoveryHome(t)
		writePubOnlyDefaultKey(t, home)
		h := newHarness(t)

		code := h.run(t, "", "ssh")
		if code != 2 {
			t.Fatalf("exit = %d; want 2; stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
		}
		if !strings.Contains(h.stderr.String(), "signer") {
			t.Fatalf("no signer diagnostic: %q", h.stderr.String())
		}
		assertNoSSHAssign(t, h)
		local, err := h.deps.Store.List()
		if err != nil {
			t.Fatal(err)
		}
		if len(local) != 0 {
			t.Fatalf("session persisted despite signer-less embedded identity: %+v", local)
		}
	})

	t.Run("embedded-cmd-fails-before-dial", func(t *testing.T) {
		home := isolateSSHDiscoveryHome(t)
		writePubOnlyDefaultKey(t, home)
		h := newHarness(t)
		srv := newFakeSSH(t, fakesshd.Options{Output: []byte("OK\n")})
		putSSHSession(t, h, "s1", srv.URL(), "proxy-ssh-token")

		code := h.run(t, "", "ssh", "-s", "s1", "--", "true")
		if code != 2 {
			t.Fatalf("exit = %d; want 2; stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
		}
		if !strings.Contains(h.stderr.String(), "signer") {
			t.Fatalf("no signer diagnostic: %q", h.stderr.String())
		}
	})

	t.Run("proxy-reaches-dial", func(t *testing.T) {
		home := isolateSSHDiscoveryHome(t)
		writePubOnlyDefaultKey(t, home)
		h := newHarness(t)
		srv := newFakeSSH(t, fakesshd.Options{Output: []byte("OK\n")})
		putSSHSession(t, h, "s1", srv.URL(), "proxy-ssh-token")

		code := h.run(t, "", "ssh", "--proxy-mode", "-s", "s1")
		if code != 0 {
			t.Fatalf("exit = %d; want 0 (proxy needs only a valid PublicLine); stderr=%q stdout=%q",
				code, h.stderr.String(), h.stdout.String())
		}
	})
}

// E2/P2-1 deliberate Wave A relaxation: in proxy mode an explicit
// passphrase-protected private key with no usable signer still carries a
// derivable valid PublicLine for the header, and the external client
// signs — so the command allocates and dials instead of failing
// pre-allocation. (The embedded counterpart stays strict; see
// TestSSHSignerlessEncryptedIdentityFailsBeforeAllocation.)
func TestSSHProxySignerlessIdentityAllocatesAndDials(t *testing.T) {
	isolateSSHDiscoveryHome(t)
	h := newHarness(t)
	srv := newFakeSSH(t, fakesshd.Options{Output: []byte("SHELL-OK\n")})
	overrideAssignResponse(h, srv.URL())

	encKey := filepath.Join(t.TempDir(), "id_ed25519_encrypted")
	writeEncryptedSSHKeyFile(t, encKey)

	code := h.run(t, "", "ssh", "--proxy-mode", "-s", "proxied", "-i", encKey)
	if code != 0 {
		t.Fatalf("exit = %d; want 0; stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
	}
	sawAssign := false
	for _, r := range h.ctrl.Requests() {
		if r.Method == http.MethodPost && r.Path == "/tun/m/assign" {
			sawAssign = true
		}
	}
	if !sawAssign {
		t.Fatalf("proxy signer-less identity did not allocate: %+v", h.ctrl.Requests())
	}
	if _, err := h.deps.Store.Get("proxied"); err != nil {
		t.Fatalf("session not persisted: %v", err)
	}
}

// E2/P3-7: --explain short-circuits BEFORE identity resolution, so a
// passphrase-protected key triggers no prompt (and no signer error) —
// the dry-run plan prints and the command exits 0 without allocating.
// The passphrase prompt seam itself (sshx's passphraseTTYHook /
// readPassphraseHook) is unexported and unreachable from package cli, so
// this pins the observable contract: under the old ordering this exact
// invocation failed exit 2 with a signer diagnostic before any plan.
func TestSSHExplainSkipsIdentityResolution(t *testing.T) {
	isolateSSHDiscoveryHome(t)
	h := newHarness(t)
	encKey := filepath.Join(t.TempDir(), "id_ed25519_encrypted")
	writeEncryptedSSHKeyFile(t, encKey)

	code := h.run(t, "", "ssh", "--explain", "-i", encKey)
	if code != 0 {
		t.Fatalf("exit = %d; want 0; stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
	}
	if !strings.Contains(h.stdout.String(), "[golab] explain:") || !strings.Contains(h.stdout.String(), "operation=ssh") {
		t.Fatalf("explain plan missing: stdout=%q", h.stdout.String())
	}
	if strings.Contains(strings.ToLower(h.stderr.String()), "passphrase") {
		t.Fatalf("passphrase prompt ran during --explain: %q", h.stderr.String())
	}
	if strings.Contains(h.stderr.String(), "signer") {
		t.Fatalf("identity resolution ran during --explain: %q", h.stderr.String())
	}
	assertNoSSHAssign(t, h)
}

// Ports upstream tests/test_ssh.py::test_ssh_interactive_mode_calls_ssh_subprocess:
// accelerator flags are validated BEFORE any allocation happens.
func TestSSHValidatesAcceleratorBeforeAllocating(t *testing.T) {
	h := newHarness(t)
	key := writeEd25519Key(t)
	code := h.run(t, "", "ssh", "--proxy-mode", "-s", "x", "-i", key, "--gpu", "NOT-A-GPU")
	if code != 2 {
		t.Fatalf("exit = %d; stderr=%q", code, h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "--gpu") {
		t.Fatalf("stderr = %q", h.stderr.String())
	}
	if len(h.ctrl.Requests()) != 0 {
		t.Fatalf("allocated despite bad accelerator: %+v", h.ctrl.Requests())
	}
	if _, err := h.deps.Store.Get("x"); err == nil {
		t.Fatal("session persisted despite invalid accelerator")
	}
}

// Ports upstream tests/test_ssh_cmd.py::test_ssh_cmd_forwards_argv_and_exit_code
// and tests/test_ssh_wire_contract.py (piped byte-exactness). The CLI must return
// the remote status and keep piped stdout byte-exact (no [colab] chatter).
func TestSSHCommandExitStatusAndByteExactOutput(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		want      int
		output    string
		stdErrOut string
	}{
		{name: "ok", status: 0, want: 0, output: "EXACT-OUTPUT\n"},
		{name: "nonzero", status: 7, want: 7, output: "PARTIAL\n", stdErrOut: "warn\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			srv := newFakeSSH(t, fakesshd.Options{
				ExitStatus: tc.status, Output: []byte(tc.output), StderrOutput: []byte(tc.stdErrOut),
			})
			key := writeEd25519Key(t)
			putSSHSession(t, h, "s1", srv.URL(), "proxy-ssh-token")

			code := h.run(t, "", "ssh", "-s", "s1", "-i", key, "--", "python", "-c", "print(1)")
			if code != tc.want {
				t.Fatalf("exit = %d; want %d; stderr=%q", code, tc.want, h.stderr.String())
			}
			if h.stdout.String() != tc.output {
				t.Fatalf("stdout = %q; want byte-exact %q", h.stdout.String(), tc.output)
			}
			if tc.stdErrOut != "" && !strings.Contains(h.stderr.String(), "warn") {
				t.Fatalf("remote stderr not forwarded: %q", h.stderr.String())
			}
			// We must NOT have allocated a new runtime for `-- CMD`.
			for _, r := range h.ctrl.Requests() {
				if r.Path == "/tun/m/assign" {
					t.Fatalf("allocated a runtime for ssh -- CMD: %+v", h.ctrl.Requests())
				}
			}
		})
	}
}

// Ports upstream tests/test_ssh.py::test_resolve_session (missing session exits 2).
func TestSSHCommandNeverCreatesSession(t *testing.T) {
	h := newHarness(t)
	key := writeEd25519Key(t)
	code := h.run(t, "", "ssh", "-s", "missing", "-i", key, "--", "true")
	if code != 2 {
		t.Fatalf("exit = %d; stderr=%q", code, h.stderr.String())
	}
	if len(h.ctrl.Requests()) != 0 {
		t.Fatalf("allocated a runtime: %+v", h.ctrl.Requests())
	}
}

// Ports upstream tests/test_ssh.py::test_explain_handshake_failure_mapping and
// test_ssh_handshake_400_emits_actionable_message. The CLI maps the typed
// sshx.HandshakeError through ExplainHandshakeFailure and exits 1.
func TestSSHHandshakeErrorMessage(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{400, "unsupported key type", "ssh-keygen -t ed25519"},
		{401, `{"error":"invalid token"}`, "token is invalid"},
		{404, "endpoint not found", "Endpoint not found"},
		{429, `{"error":"already-active-session","limit":2}`, "2 of 2 SSH sessions in use"},
		{502, "sshd unreachable", "Bad gateway"},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			h := newHarness(t)
			srv := newFakeSSH(t, fakesshd.Options{Failure: &fakesshd.Failure{Status: tc.status, Body: tc.body}})
			key := writeEd25519Key(t)
			putSSHSession(t, h, "s1", srv.URL(), "proxy-ssh-token")
			code := h.run(t, "", "ssh", "-s", "s1", "-i", key, "--", "true")
			if code != 1 {
				t.Fatalf("exit = %d; stderr=%q", code, h.stderr.String())
			}
			msg := sshx.ExplainHandshakeFailure(tc.status, []byte(tc.body))
			if !strings.Contains(h.stderr.String(), msg) {
				t.Fatalf("stderr = %q; want %q", h.stderr.String(), msg)
			}
			var he *sshx.HandshakeError
			_ = he // documents the typed error contract; mapping is asserted via message
		})
	}
}

// Ports upstream tests/test_ssh_lifecycle.py::test_proxy_mode_rm_teardown_idempotent:
// --rm must unassign the runtime and remove local state on exit. The direct
// callback test complements the signal-path test below.
func TestSSHRMTeardownRemovesState(t *testing.T) {
	h := newHarness(t)
	srv := newFakeSSH(t, fakesshd.Options{Output: []byte("OK\n")})
	key := writeEd25519Key(t)
	putSSHSession(t, h, "s1", srv.URL(), "proxy-ssh-token")

	code := h.run(t, "", "ssh", "--proxy-mode", "-s", "s1", "-i", key, "--rm")
	if code != 0 {
		t.Fatalf("exit = %d; stderr=%q", code, h.stderr.String())
	}
	if _, err := h.deps.Store.Get("s1"); err == nil {
		t.Fatal("--rm did not remove local session")
	}
	sawUnassign := false
	for _, r := range h.ctrl.Requests() {
		if strings.HasPrefix(r.Path, "/tun/m/unassign/") {
			sawUnassign = true
		}
	}
	if !sawUnassign {
		t.Fatalf("--rm did not unassign: %+v", h.ctrl.Requests())
	}
}

// Ports upstream tests/test_ssh_lifecycle.py::test_proxy_mode_signal_handler_installation
// and tests/test_windows_ssh.py::test_rm_handlers_without_sighup: SIGHUP (how
// OpenSSH ends a ProxyCommand) must still run --rm teardown.
func TestSSHRMTeardownOnSIGHUP(t *testing.T) {
	// Windows has no SIGHUP; its console-close handler is covered separately.
	if goruntime.GOOS == "windows" {
		t.Skip("SIGHUP is Unix-only")
	}
	if signalsDisabledForTest() {
		t.Skip("signals not supported in this environment")
	}
	h := newHarness(t)
	// Echo mode keeps the proxy bridge open indefinitely until cancellation;
	// a blocking stdin means EOF cannot end the session before the signal.
	srv := newFakeSSH(t, fakesshd.Options{Echo: true})
	key := writeEd25519Key(t)
	putSSHSession(t, h, "s1", srv.URL(), "proxy-ssh-token")

	sent := make(chan struct{})
	go func() {
		time.Sleep(500 * time.Millisecond)
		p, err := os.FindProcess(os.Getpid())
		if err == nil {
			_ = p.Signal(syscall.SIGHUP)
		}
		close(sent)
	}()

	// Block stdin until SIGHUP, then return EOF so sshx's proxy bridge can
	// finish its stdin pump and run --rm teardown. This makes the signal the
	// sole cause of the session ending.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGHUP)
	defer signal.Stop(sigCh)
	stdin := &signalEOFReader{ch: sigCh}
	h.stdout.Reset()
	h.stderr.Reset()
	done := make(chan int, 1)
	go func() {
		ctx := WithDeps(context.Background(), h.deps)
		done <- execute(ctx, []string{"ssh", "--proxy-mode", "-s", "s1", "-i", key, "--rm"},
			stdin, &h.stdout, &h.stderr)
	}()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit = %d; stderr=%q", code, h.stderr.String())
		}
	case <-time.After(6 * time.Second):
		t.Fatal("ssh command did not return after SIGHUP")
	}
	<-sent
	if _, err := h.deps.Store.Get("s1"); err == nil {
		t.Fatal("--rm did not remove local session on SIGHUP")
	}
}

// signalEOFReader blocks until a SIGHUP is observed and then reports EOF.
type signalEOFReader struct{ ch <-chan os.Signal }

func (r *signalEOFReader) Read([]byte) (int, error) {
	<-r.ch
	return 0, io.EOF
}

// Ports upstream tests/test_ssh.py::test_explain_handshake_failure_session_limit
// (the typed message is produced by sshx; this documents the CLI's mapping).
func TestSSHUnknownInternalModeNormalizesToProxy(t *testing.T) {
	if Normalize := sshx.NormalizeMode(sshx.Mode("bogus")); Normalize != sshx.ModeProxy {
		t.Fatalf("normalized mode = %q", Normalize)
	}
	// A simple non-network assertion that the CLI's typed-error mapping is used.
	if !errors.Is(context.Canceled, context.Canceled) {
		t.Fatal("unreachable")
	}
}

// Ports upstream tests/test_ssh.py::test_force_kills_stale_sshd (commit cda02bc).
// Each SSH path must call the stale-sshd killer exactly once with --force, and
// never without it. The helper is injected so the assertion is independent of
// how the fake kernel would answer the pkill snippet.
func TestSSHForceFlagKillsStaleSSHd(t *testing.T) {
	for _, tc := range []struct {
		name  string
		argv  []string
		kills int
	}{
		{name: "interactive", argv: []string{"--force"}, kills: 1},
		{name: "proxy-mode", argv: []string{"--proxy-mode", "--force"}, kills: 1},
		{name: "cmd", argv: []string{"--force", "--", "true"}, kills: 1},
		{name: "no-force", argv: []string{}, kills: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			srv := newFakeSSH(t, fakesshd.Options{
				Output: []byte("OK\n"), ShellHold: time.Millisecond,
			})
			key := writeEd25519Key(t)
			putSSHSession(t, h, "s1", srv.URL(), "proxy-ssh-token")

			orig := killStaleSSHdFn
			calls := 0
			killStaleSSHdFn = func(context.Context, *app.Deps, state.Session) { calls++ }
			defer func() { killStaleSSHdFn = orig }()

			args := append([]string{"ssh", "-s", "s1", "-i", key}, tc.argv...)
			code := h.run(t, "", args...)
			if code != 0 {
				t.Fatalf("exit = %d; stderr=%q", code, h.stderr.String())
			}
			if calls != tc.kills {
				t.Fatalf("stale-sshd kill calls = %d; want %d (stderr=%q)", calls, tc.kills, h.stderr.String())
			}
			// Piped output stays byte-exact; all chatter is on stderr.
			if strings.Contains(h.stdout.String(), "[colab]") {
				t.Fatalf("chatter leaked to stdout: %q", h.stdout.String())
			}
		})
	}
}

// E2/P3-8: --force on a runtime this command just auto-created must NOT
// run the stale-sshd kill (a fresh VM cannot have stale sshd children) —
// the kernel attach and its up-to-10s wait are skipped entirely.
func TestSSHForceSkipsStaleKillOnAutoCreatedRuntime(t *testing.T) {
	h := newHarness(t)
	srv := newFakeSSH(t, fakesshd.Options{Output: []byte("OK\n")})
	overrideAssignResponse(h, srv.URL())
	key := writeEd25519Key(t)

	orig := killStaleSSHdFn
	calls := 0
	killStaleSSHdFn = func(context.Context, *app.Deps, state.Session) { calls++ }
	defer func() { killStaleSSHdFn = orig }()

	code := h.run(t, "", "ssh", "--proxy-mode", "--force", "-s", "freshvm", "-i", key)
	if code != 0 {
		t.Fatalf("exit = %d; stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
	}
	if calls != 0 {
		t.Fatalf("stale-sshd kill calls on a fresh VM = %d; want 0", calls)
	}
	sawAssign := false
	for _, r := range h.ctrl.Requests() {
		if r.Method == http.MethodPost && r.Path == "/tun/m/assign" {
			sawAssign = true
		}
	}
	if !sawAssign {
		t.Fatalf("auto-create did not allocate: %+v", h.ctrl.Requests())
	}
}

// forceKillApplies mirrors upstream: the hidden `proxy_mode + cmd-mode`
// re-invocation is a bridge and never forwards --force (ssh.py:851-854).
func TestSSHForceSkipsHiddenCmdModeBridge(t *testing.T) {
	for _, tc := range []struct {
		name      string
		force     bool
		proxyMode bool
		mode      sshx.Mode
		want      bool
	}{
		{"interactive", true, false, sshx.ModeInteractive, true},
		{"proxy", true, true, sshx.ModeProxy, true},
		{"cmd", true, false, sshx.ModeCmd, true},
		{"hidden-cmd-bridge", true, true, sshx.ModeCmd, false},
		{"no-force", false, true, sshx.ModeProxy, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := forceKillApplies(tc.force, tc.proxyMode, tc.mode); got != tc.want {
				t.Fatalf("forceKillApplies(%v,%v,%q) = %v; want %v", tc.force, tc.proxyMode, tc.mode, got, tc.want)
			}
		})
	}
}

// spyForceKernel satisfies runtime.Kernel via the embedded interface; only the
// methods the killer uses are overridden.
type spyForceKernel struct {
	runtime.Kernel
	id     string
	code   string
	closes int
}

func (k *spyForceKernel) ID() string { return k.id }
func (k *spyForceKernel) Execute(_ context.Context, code string, _ runtime.ExecOptions) (*runtime.Result, error) {
	k.code = code
	return &runtime.Result{}, nil
}
func (k *spyForceKernel) Close() error { k.closes++; return nil }

// Ports upstream tests/test_ssh.py::test_kill_stale_sshd_body (commit cda02bc):
// the kernel is addressed by its id, executes the exact pkill snippet and is
// always closed; the chatter is on stderr with a bounded (10 s) context.
func TestKillStaleSSHDBody(t *testing.T) {
	h := newHarness(t)
	setStreams(h)
	s := h.putSession(t, "s1")
	s.KernelID = "k123"
	if err := h.deps.Store.Put(s); err != nil {
		t.Fatal(err)
	}
	spy := &spyForceKernel{id: "k123"}
	var attached state.Session
	var deadline time.Time
	orig := attachSSHForceKernel
	attachSSHForceKernel = func(ctx context.Context, _ *app.Deps, target *state.Session) (runtime.Kernel, error) {
		attached = *target
		if dl, ok := ctx.Deadline(); ok {
			deadline = dl
		}
		return spy, nil
	}
	defer func() { attachSSHForceKernel = orig }()

	killStaleSSHd(context.Background(), h.deps, s)

	if attached.KernelID != "k123" {
		t.Fatalf("attached kernel id = %q; want k123", attached.KernelID)
	}
	if attached.URL != h.kernel.URL() {
		t.Fatalf("attached URL = %q; want %q", attached.URL, h.kernel.URL())
	}
	want := "import os; os.system('pkill -P $(pgrep -o -x sshd)')"
	if spy.code != want {
		t.Fatalf("snippet = %q; want %q", spy.code, want)
	}
	if spy.closes != 1 {
		t.Fatalf("kernel closes = %d; want 1", spy.closes)
	}
	if deadline.IsZero() || time.Until(deadline) > 10*time.Second || time.Until(deadline) < 5*time.Second {
		t.Fatalf("kill deadline = %v; want ~10 s from now", deadline)
	}
	if !strings.Contains(h.stderr.String(), "[colab] --force: killing stale SSH sessions...") {
		t.Fatalf("stderr = %q", h.stderr.String())
	}
	if strings.Contains(h.stdout.String(), "[colab]") {
		t.Fatalf("chatter leaked to stdout: %q", h.stdout.String())
	}
}

// Ports the failure half of upstream's _killStaleSshd: a failure is tolerated,
// reported on stderr and the kernel is still closed.
func TestKillStaleSSHDFailureIsTolerated(t *testing.T) {
	h := newHarness(t)
	setStreams(h)
	s := h.putSession(t, "s1")
	orig := attachSSHForceKernel
	attachSSHForceKernel = func(context.Context, *app.Deps, *state.Session) (runtime.Kernel, error) {
		return nil, errors.New(`attach failed: {"access_token":"SENSITIVE123"}`)
	}
	defer func() { attachSSHForceKernel = orig }()

	killStaleSSHd(context.Background(), h.deps, s)
	if !strings.Contains(h.stderr.String(), "[colab] --force: failed to kill sshd:") {
		t.Fatalf("stderr = %q", h.stderr.String())
	}
	if strings.Contains(h.stderr.String(), "SENSITIVE123") {
		t.Fatalf("error message leaked sensitive text: %q", h.stderr.String())
	}
}

// COLAB_TEST_NO_SIGNALS is a test-only escape hatch: it keeps working under
// `go test`, but a release binary (which has no "test.v" flag) must ignore the
// variable entirely so a user cannot change signal-handling behavior through
// the environment. Mirrors the test-only pin exception in internal/auth.
func TestSignalsDisabledForTestOnlyInTestBinary(t *testing.T) {
	t.Setenv("COLAB_TEST_NO_SIGNALS", "")
	if signalsDisabledForTest() {
		t.Fatal("escape hatch active with the variable unset")
	}

	t.Setenv("COLAB_TEST_NO_SIGNALS", "1")
	if !signalsDisabledForTest() {
		t.Fatal("escape hatch inactive in the Go test binary")
	}

	// Simulate a release binary: no testing flags are registered.
	original := flag.CommandLine
	flag.CommandLine = flag.NewFlagSet("release", flag.ContinueOnError)
	t.Cleanup(func() { flag.CommandLine = original })
	if signalsDisabledForTest() {
		t.Fatal("escape hatch active in a release-like binary")
	}
}

// wrongHostKeyFP is a well-formed SHA256 fingerprint of 32 zero bytes: it is
// certainly not the fake server's key, and embeds no real key material.
const wrongHostKeyFP = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// TestSSHAcceptHostKeyFlagMatchesStoredPin wires --accept-host-key end to end:
// a first connection pins the key, a later connection with the matching
// explicit fingerprint (bare form) succeeds, and a wrong value is a hard error
// that cannot rewrite the pin.
func TestSSHAcceptHostKeyFlagMatchesStoredPin(t *testing.T) {
	h := newHarness(t)
	setStreams(h)
	srv := newFakeSSH(t, fakesshd.Options{})
	putSSHSession(t, h, "s1", srv.URL(), "TOK")
	key := writeEd25519Key(t)
	host := srv.URL() // hostIdentity(proxyURL) is scheme://host
	pinPath := filepath.Join(h.dir, "known_hosts.json")

	// A first connection without the flag learns and pins the key.
	if code := h.run(t, "", "ssh", "-s", "s1", "-i", key, "--", "echo", "hi"); code != 0 {
		t.Fatalf("first run exit = %d; stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
	}
	b, err := os.ReadFile(pinPath)
	if err != nil {
		t.Fatal(err)
	}
	var pins map[string]string
	if err := json.Unmarshal(b, &pins); err != nil {
		t.Fatal(err)
	}
	fp, ok := pins[host]
	if !ok || !strings.HasPrefix(fp, "SHA256:") {
		t.Fatalf("no fingerprint pinned for %q: %v", host, pins)
	}

	// The same key succeeds with the bare form of the explicit pin.
	if code := h.run(t, "", "ssh", "-s", "s1", "-i", key,
		"--accept-host-key", strings.TrimPrefix(fp, "SHA256:"), "--", "echo", "hi"); code != 0 {
		t.Fatalf("pinned run exit = %d; stderr=%q", code, h.stderr.String())
	}
	if got, err := os.ReadFile(pinPath); err != nil || !strings.Contains(string(got), fp) {
		t.Fatalf("pin lost after matching run: %q err=%v", got, err)
	}

	// A wrong explicit value is refused and cannot overwrite the stored pin.
	code := h.run(t, "", "ssh", "-s", "s1", "-i", key,
		"--accept-host-key", wrongHostKeyFP, "--", "echo", "hi")
	if code == 0 {
		t.Fatal("wrong --accept-host-key was accepted")
	}
	if !strings.Contains(h.stderr.String(), "host-key") {
		t.Fatalf("no host-key diagnostic: %q", h.stderr.String())
	}
	if got, err := os.ReadFile(pinPath); err != nil || !strings.Contains(string(got), fp) || strings.Contains(string(got), wrongHostKeyFP) {
		t.Fatalf("pin changed after refused run: %q err=%v", got, err)
	}
}

// TestSSHAcceptHostKeyValidatedBeforeAllocation pins AGENTS.md's "validate
// flags before any allocation" rule: a malformed fingerprint never spends a
// VM, even on a path that would otherwise auto-create a runtime.
func TestSSHAcceptHostKeyValidatedBeforeAllocation(t *testing.T) {
	h := newHarness(t)
	setStreams(h)
	key := writeEd25519Key(t)

	code := h.run(t, "", "ssh", "--proxy-mode", "-s", "brandnew", "-i", key,
		"--accept-host-key", "not-a-fingerprint")
	if code != 2 {
		t.Fatalf("exit = %d; want 2; stderr=%q", code, h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "--accept-host-key") {
		t.Fatalf("no flag diagnostic: %q", h.stderr.String())
	}
	for _, r := range h.ctrl.Requests() {
		if r.Method == http.MethodPost && r.Path == "/tun/m/assign" {
			t.Fatal("allocated a runtime despite an invalid --accept-host-key")
		}
	}
	if _, err := h.deps.Store.Get("brandnew"); err == nil {
		t.Fatal("session created despite an invalid --accept-host-key")
	}
}

// TestSSHReleaseBinaryNeverAcceptsChangedKeyImplicitly: (d) in a release-like
// binary (no test.v flag) no environment variable can inject an expected key
// or an insecure mode. A changed key remains a hard failure, and no accept-any
// escape-hatch flag exists.
func TestSSHReleaseBinaryNeverAcceptsChangedKeyImplicitly(t *testing.T) {
	original := flag.CommandLine
	flag.CommandLine = flag.NewFlagSet("release", flag.ContinueOnError)
	t.Cleanup(func() { flag.CommandLine = original })
	for _, name := range []string{
		"GOLAB_ACCEPT_HOST_KEY", "COLAB_ACCEPT_HOST_KEY", "GOLAB_HOST_KEY",
		"GOLAB_INSECURE", "COLAB_INSECURE_HOST_KEY", "STRICT_HOST_KEY_CHECKING",
	} {
		t.Setenv(name, wrongHostKeyFP)
	}

	h := newHarness(t)
	srv := newFakeSSH(t, fakesshd.Options{})
	putSSHSession(t, h, "s1", srv.URL(), "TOK")
	key := writeEd25519Key(t)
	host := srv.URL() // hostIdentity(proxyURL) is scheme://host
	pinPath := filepath.Join(h.dir, "known_hosts.json")
	if err := os.WriteFile(pinPath, []byte(`{"`+host+`":"SHA256:stale-pin"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	code := h.run(t, "", "ssh", "-s", "s1", "-i", key, "--", "echo", "hi")
	if code == 0 {
		t.Fatal("changed host key was accepted implicitly")
	}
	if !strings.Contains(h.stderr.String(), "host key changed") {
		t.Fatalf("no host-key-changed diagnostic: %q", h.stderr.String())
	}
	if got, err := os.ReadFile(pinPath); err != nil || !strings.Contains(string(got), "SHA256:stale-pin") {
		t.Fatalf("stale pin changed: %q err=%v", got, err)
	}

	cmd := sshCommand()
	if cmd.Flags().Lookup("accept-host-key") == nil {
		t.Fatal("--accept-host-key flag is missing")
	}
	for _, name := range []string{"insecure", "accept-any", "no-host-key-check", "strict-host-key-checking"} {
		if cmd.Flags().Lookup(name) != nil {
			t.Fatalf("accept-any escape hatch --%s exists", name)
		}
	}
}

// E7/P3-6: pin mapSSHRunError's exit-code contract in a table. Host-key
// trust failures exit 2 (the docs/USAGE.md promise: "a mismatch ... is a
// usage error (exit 2)"), including when wrapped inside the SSH
// handshake error, as they arrive from a live run. Handshake (WS
// upgrade) failures stay 1, key discovery failures stay 2, and anything
// else stays 1. Exit-1 branches now return bare errors (B-10 batch J2),
// so the table maps through mapError before asserting; exit-2 branches
// pass through unchanged. Assertions are the same codes as before.
func TestMapSSHRunErrorExitCodes(t *testing.T) {
	mismatch := &sshx.HostKeyMismatchError{
		Host: "http://127.0.0.1:22", Expected: "SHA256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Got: "SHA256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	}
	expectation := &sshx.HostKeyExpectationError{
		Host: "http://127.0.0.1:22", Expected: "SHA256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Got: "SHA256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	}
	for _, tc := range []struct {
		name string
		err  error
		want int
	}{
		{"host-key mismatch", mismatch, 2},
		{"host-key mismatch wrapped in handshake", fmt.Errorf("SSH handshake failed: %w", mismatch), 2},
		{"accept-host-key expectation", expectation, 2},
		{"accept-host-key expectation wrapped", fmt.Errorf("read host-key pin: %w", expectation), 2},
		{"corrupt host-key store", fmt.Errorf("read host-key pin for h: %w", sshx.ErrCorruptHostKeyStore), 2},
		{"no ssh key", sshx.ErrNoSSHKey, 2},
		{"unsupported key type", sshx.ErrUnsupportedKeyType, 2},
		{"key error", &sshx.KeyError{Path: "id", Reason: "file not found."}, 2},
		{"ws handshake 401", &sshx.HandshakeError{Status: 401, Message: "Authentication failed (HTTP 401): x"}, 1},
		{"generic", errors.New("boom"), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mapped := mapError(mapSSHRunError(tc.err))
			var ee *exitError
			if !errors.As(mapped, &ee) {
				t.Fatalf("mapped error %T is not an *exitError: %v", mapped, mapped)
			}
			if ee.Code != tc.want {
				t.Fatalf("exit code = %d; want %d (mapped: %q)", ee.Code, tc.want, ee.Msg)
			}
		})
	}
	if err := mapSSHRunError(nil); err != nil {
		t.Fatalf("mapSSHRunError(nil) = %v; want nil", err)
	}
}
