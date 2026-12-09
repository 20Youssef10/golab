package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/20Youssef10/golab/internal/app"
	"github.com/20Youssef10/golab/internal/auth"
	"github.com/20Youssef10/golab/internal/cli/logoutcmd"
	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/state"
)

// fakeClearer implements both auth.Provider and auth.TokenClearer so the CLI's
// type assertion can be exercised without touching a real keyring.
type fakeClearer struct {
	result auth.ClearTokenResult
	err    error
	calls  int
}

func (f *fakeClearer) HTTPClient(context.Context, []string) (*http.Client, error) {
	return nil, errors.New("not used by logout tests")
}

func (f *fakeClearer) ClearToken(context.Context) (auth.ClearTokenResult, error) {
	f.calls++
	return f.result, f.err
}

// runWithExtraCommands executes a command tree that also contains commands
// whose registration lives outside this file (logout is wired by the
// orchestrator in register.go, which this subagent does not own).
func runWithExtraCommands(t *testing.T, d *app.Deps, stdin string, extra []*cobra.Command, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	root := NewRootCommand(strings.NewReader(stdin), &out, &errOut)
	root.AddCommand(extra...)
	root.SetArgs(args)
	ctx := WithDeps(context.Background(), d)
	err := root.ExecuteContext(ctx)
	if err == nil {
		return 0, out.String(), errOut.String()
	}
	mapped := mapError(err)
	var ee *exitError
	if errors.As(mapped, &ee) {
		if ee.Msg != "" {
			fmt.Fprintln(&errOut, ee.Msg)
		}
		return ee.Code, out.String(), errOut.String()
	}
	fmt.Fprintln(&errOut, mapped)
	return 1, out.String(), errOut.String()
}

func runLogout(t *testing.T, d *app.Deps, args ...string) (int, string, string) {
	t.Helper()
	return runWithExtraCommands(t, d, "", []*cobra.Command{logoutcmd.LogoutCommand()}, args...)
}

// writeRawSessions writes entries straight into sessions.json, bypassing
// Store.Put validation. A session whose Name fails state.ValidateName is thus
// readable by Store.List but cannot be re-written by logout's Store.Put — a
// deterministic way to inject a blanking failure without a fake store.
func writeRawSessions(t *testing.T, h *testHarness, sessions map[string]state.Session) {
	t.Helper()
	b, err := json.MarshalIndent(sessions, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.deps.Store.Path(), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestLogoutRemovesToken ports upstream tests/test_cli.py::test_cli_logout_removes_token.
func TestLogoutRemovesToken(t *testing.T) {
	h := newHarness(t)
	clearer := &fakeClearer{result: auth.ClearTokenResult{Removed: true}}
	h.deps.Auth = clearer

	code, stdout, stderr := runLogout(t, h.deps, "logout")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	if clearer.calls != 1 {
		t.Fatalf("ClearToken calls = %d, want 1", clearer.calls)
	}
	if !strings.Contains(stderr, "Logged out.") {
		t.Fatalf("stderr = %q; stdout = %q", stderr, stdout)
	}
}

// TestLogoutAlreadyLoggedOut ports upstream
// tests/test_cli.py::test_cli_logout_already_logged_out.
func TestLogoutAlreadyLoggedOut(t *testing.T) {
	h := newHarness(t)
	h.deps.Auth = &fakeClearer{result: auth.ClearTokenResult{}}

	code, stdout, stderr := runLogout(t, h.deps, "logout")
	if code != 0 || !strings.Contains(stderr, "Already logged out.") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

// TestLogoutInvalidatesSessionTokensAndWarns ports upstream
// tests/test_cli.py::test_cli_logout_invalidates_session_tokens_and_warns.
func TestLogoutInvalidatesSessionTokensAndWarns(t *testing.T) {
	h := newHarness(t)
	h.putSession(t, "s1")
	h.deps.Auth = &fakeClearer{result: auth.ClearTokenResult{Removed: true}}

	code, _, stderr := runLogout(t, h.deps, "logout")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	s, err := h.deps.Store.Get("s1")
	if err != nil {
		t.Fatal(err)
	}
	if s.Token.Reveal() != "" || s.TokenExpiresAt != nil {
		t.Fatalf("stale proxy token survived logout: %+v", s)
	}
	if !strings.Contains(stderr, "Logged out.") {
		t.Fatalf("stderr = %q", stderr)
	}
	if !strings.Contains(stderr, "1 local session(s)") || !strings.Contains(stderr, "previous account") {
		t.Fatalf("stderr = %q", stderr)
	}
}

// TestLogoutBlanksAllSessionsExitsZero asserts the happy path still exits 0
// after blanking the proxy token of every cached session.
func TestLogoutBlanksAllSessionsExitsZero(t *testing.T) {
	h := newHarness(t)
	h.putSession(t, "s1")
	h.putSession(t, "s2")
	h.deps.Auth = &fakeClearer{result: auth.ClearTokenResult{Removed: true}}

	code, _, stderr := runLogout(t, h.deps, "logout")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	for _, name := range []string{"s1", "s2"} {
		s, err := h.deps.Store.Get(name)
		if err != nil {
			t.Fatal(err)
		}
		if s.Token.Reveal() != "" || s.TokenExpiresAt != nil {
			t.Fatalf("stale proxy token survived for %s: %+v", name, s)
		}
	}
	if strings.Contains(stderr, "Failed to clear") {
		t.Fatalf("unexpected failure message on success path: %q", stderr)
	}
	if !strings.Contains(stderr, "Logged out.") {
		t.Fatalf("stderr = %q", stderr)
	}
}

// TestLogoutPutFailureExitsNonzero guards defect 3.8: a failed proxy-token
// blanking must not exit 0 with a usable token still on disk.
func TestLogoutPutFailureExitsNonzero(t *testing.T) {
	h := newHarness(t)
	const tokenCanary = "logout-put-failure-token-DO-NOT-LEAK"
	writeRawSessions(t, h, map[string]state.Session{
		"s1": {
			Name:  "bad/name", // fails state.ValidateName inside Store.Put
			Token: logx.NewSecret(tokenCanary),
		},
	})
	h.deps.Auth = &fakeClearer{result: auth.ClearTokenResult{Removed: true}}

	code, stdout, stderr := runLogout(t, h.deps, "logout")
	if code != 1 {
		t.Fatalf("exit=%d want 1; stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "Failed to clear") {
		t.Fatalf("missing failure message: stderr=%q", stderr)
	}
	if !strings.Contains(stderr, "s1") || !strings.Contains(stderr, "1 local session") {
		t.Fatalf("failure message must name the session/count: stderr=%q", stderr)
	}
	if strings.Contains(stdout+stderr, tokenCanary) {
		t.Fatalf("token leaked: stdout=%q stderr=%q", stdout, stderr)
	}
}

// TestLogoutAccumulatesPutFailures verifies every session is attempted even
// after one blanking fails, and the count of failures is reported.
func TestLogoutAccumulatesPutFailures(t *testing.T) {
	h := newHarness(t)
	writeRawSessions(t, h, map[string]state.Session{
		"s1": {Name: "bad/name1", Token: logx.NewSecret("t1")},
		"s2": {Name: "bad/name2", Token: logx.NewSecret("t2")},
	})
	h.deps.Auth = &fakeClearer{result: auth.ClearTokenResult{Removed: true}}

	code, _, stderr := runLogout(t, h.deps, "logout")
	if code != 1 {
		t.Fatalf("exit=%d want 1; stderr=%q", code, stderr)
	}
	if !strings.Contains(stderr, "'s1'") || !strings.Contains(stderr, "'s2'") {
		t.Fatalf("both per-session warnings required: stderr=%q", stderr)
	}
	if !strings.Contains(stderr, "2 local session") {
		t.Fatalf("failure count missing: stderr=%q", stderr)
	}
}

// TestLogoutResetsCachedAPICapabilities ports upstream
// tests/test_cli.py::test_cli_logout_resets_cached_api_capabilities.
func TestLogoutResetsCachedAPICapabilities(t *testing.T) {
	h := newHarness(t)
	yes, no := true, false
	settings := state.DefaultSettings()
	settings.PublicAPISupported = &yes
	settings.TunnelAPISupported = &no
	if err := h.deps.SettingsStore.Save(settings); err != nil {
		t.Fatal(err)
	}
	h.deps.Auth = &fakeClearer{result: auth.ClearTokenResult{Removed: true}}

	code, _, stderr := runLogout(t, h.deps, "logout")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	got, err := h.deps.SettingsStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.PublicAPISupported != nil || got.TunnelAPISupported != nil {
		t.Fatalf("capability flags not reset: %+v", got)
	}
	if !strings.Contains(stderr, "Logged out.") {
		t.Fatalf("stderr = %q", stderr)
	}
}

// TestLogoutStoreErrorWarnsAndFails ports upstream
// tests/test_cli.py::test_cli_logout_store_error_warns_without_crashing.
// Corrected contract (defect 3.8): a Store.List failure leaves cached proxy
// tokens on disk, so it still warns but must exit non-zero rather than the
// upstream exit 0 that this test previously pinned.
func TestLogoutStoreErrorWarnsAndFails(t *testing.T) {
	h := newHarness(t)
	path := filepath.Join(h.dir, "sessions.json")
	if err := os.WriteFile(path, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.deps.Auth = &fakeClearer{result: auth.ClearTokenResult{Removed: true}}

	code, _, stderr := runLogout(t, h.deps, "logout")
	if code != 1 || !strings.Contains(stderr, "Failed to clear") {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stderr, "Logged out.") || !strings.Contains(stderr, "Warning:") {
		t.Fatalf("stderr=%q", stderr)
	}
}

// TestLogoutKeyringErrorExitsNonzero ports upstream
// tests/test_cli.py::test_cli_logout_keyring_error_exits_nonzero.
func TestLogoutKeyringErrorExitsNonzero(t *testing.T) {
	h := newHarness(t)
	h.deps.Auth = &fakeClearer{err: errors.New("keyring locked")}

	code, _, stderr := runLogout(t, h.deps, "logout")
	if code != 1 || !strings.Contains(stderr, "Failed to clear OAuth token") {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
}

// TestLogoutADCPrintsGcloudHint ports upstream
// tests/test_cli.py::test_cli_logout_adc_prints_gcloud_hint.
func TestLogoutADCPrintsGcloudHint(t *testing.T) {
	h := newHarness(t)
	h.deps.Config.AuthProvider = auth.AuthADC
	clearer := &fakeClearer{result: auth.ClearTokenResult{Removed: true}}
	h.deps.Auth = clearer

	code, _, stderr := runLogout(t, h.deps, "logout")
	if code != 0 {
		t.Fatalf("exit=%d", code)
	}
	if clearer.calls != 0 {
		t.Fatal("ADC logout must not clear an OAuth token")
	}
	if !strings.Contains(stderr, "gcloud auth application-default revoke") {
		t.Fatalf("stderr = %q", stderr)
	}
}

// TestLogoutNeverPrintsToken is a security regression test for the CLI layer.
func TestLogoutNeverPrintsToken(t *testing.T) {
	const canary = "logout-token-canary-DO-NOT-LEAK"
	h := newHarness(t)
	h.deps.Auth = &fakeClearer{err: fmt.Errorf(
		"exchange failed: {\"access_token\":\"%s\"}", canary)}

	_, stdout, stderr := runLogout(t, h.deps, "logout")
	for name, text := range map[string]string{"stdout": stdout, "stderr": stderr} {
		if strings.Contains(text, canary) {
			t.Errorf("%s leaked the token: %q", name, text)
		}
	}
}

// TestLogoutDoesNotStopSessions guards the explicit "do not stop running VMs"
// rule: no control-plane calls are made and sessions remain listed.
func TestLogoutDoesNotStopSessions(t *testing.T) {
	h := newHarness(t)
	h.putSession(t, "s1")
	h.deps.Auth = &fakeClearer{result: auth.ClearTokenResult{Removed: true}}

	_, _, stderr := runLogout(t, h.deps, "logout")
	if strings.Contains(strings.ToLower(stderr), "stopped") ||
		strings.Contains(strings.ToLower(stderr), "unassigned") {
		t.Fatalf("logout must not stop VMs: %q", stderr)
	}
	if _, err := h.deps.Store.Get("s1"); err != nil {
		t.Fatalf("session was removed by logout: %v", err)
	}
}

// TestLogoutIdempotent runs the command twice: the second call is a clean
// "Already logged out." with no session/config changes.
func TestLogoutIdempotent(t *testing.T) {
	h := newHarness(t)
	h.deps.Auth = &fakeClearer{result: auth.ClearTokenResult{Removed: true}}
	if code, _, _ := runLogout(t, h.deps, "logout"); code != 0 {
		t.Fatal("first logout failed")
	}
	h.deps.Auth = &fakeClearer{result: auth.ClearTokenResult{}}
	code, stdout, stderr := runLogout(t, h.deps, "logout")
	if code != 0 || !strings.Contains(stderr, "Already logged out.") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

// TestLogoutDiagnosticsOnStderr guards defect §3.9: every [colab] diagnostic
// must go to stderr so --output json keeps a clean structured stdout stream.
// Ports the stream contract of upstream tests/test_cli.py::test_cli_logout_removes_token,
// ::test_cli_logout_already_logged_out and ::test_cli_logout_adc_prints_gcloud_hint.
func TestLogoutDiagnosticsOnStderr(t *testing.T) {
	t.Run("removed", func(t *testing.T) {
		h := newHarness(t)
		h.deps.Auth = &fakeClearer{result: auth.ClearTokenResult{Removed: true}}

		code, stdout, stderr := runLogout(t, h.deps, "logout")
		if code != 0 {
			t.Fatalf("exit=%d stderr=%q", code, stderr)
		}
		if strings.Contains(stdout, "[colab]") {
			t.Fatalf("stdout must not contain [colab] diagnostics: %q", stdout)
		}
		if !strings.Contains(stderr, "[colab] Logged out.") {
			t.Fatalf("stderr = %q", stderr)
		}
	})
	t.Run("already logged out", func(t *testing.T) {
		h := newHarness(t)
		h.deps.Auth = &fakeClearer{result: auth.ClearTokenResult{}}

		code, stdout, stderr := runLogout(t, h.deps, "logout")
		if code != 0 {
			t.Fatalf("exit=%d stderr=%q", code, stderr)
		}
		if strings.Contains(stdout, "[colab]") {
			t.Fatalf("stdout must not contain [colab] diagnostics: %q", stdout)
		}
		if !strings.Contains(stderr, "[colab] Already logged out.") {
			t.Fatalf("stderr = %q", stderr)
		}
	})
	t.Run("adc hint", func(t *testing.T) {
		h := newHarness(t)
		h.deps.Config.AuthProvider = auth.AuthADC
		h.deps.Auth = &fakeClearer{result: auth.ClearTokenResult{Removed: true}}

		code, stdout, stderr := runLogout(t, h.deps, "logout")
		if code != 0 {
			t.Fatalf("exit=%d stderr=%q", code, stderr)
		}
		if strings.Contains(stdout, "[colab]") {
			t.Fatalf("stdout must not contain [colab] diagnostics: %q", stdout)
		}
		if !strings.Contains(stderr, "[colab] Using --auth=adc.") {
			t.Fatalf("stderr = %q", stderr)
		}
	})
}
