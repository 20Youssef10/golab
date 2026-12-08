package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/oauth2"
)

// Ports upstream tests/test_cli.py (utility cases): `pay` must print the
// sign-up URL and never put program output on stderr with a token attached.
func TestPayPrintsSignupURL(t *testing.T) {
	h := newHarness(t)
	code := h.run(t, "", "pay")
	if code != 0 {
		t.Fatalf("exit = %d; stderr=%q", code, h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "https://colab.research.google.com/signup") {
		t.Fatalf("stderr = %q", h.stderr.String())
	}
	if strings.Contains(h.stdout.String(), "[colab]") {
		t.Fatalf("chatter on stdout: %q", h.stdout.String())
	}
}

// Regression test for a confirmed live defect (no upstream Python port):
// accessTokenFromAuth used to overwrite client.Transport with bearerCapture,
// removing the *oauth2.Transport that attaches Authorization: Bearer. No header
// ever reached the capture, so `whoami` failed with "credentials have no access
// token after refresh" even with a valid stored refresh token. Use a real
// oauth2.NewClient with a static token source and assert the captured token.
func TestAccessTokenFromAuthCapturesBearer(t *testing.T) {
	const token = "STATIC_ACCESS_TOKEN_FOR_CAPTURE_12345"
	ctx := context.Background()
	h := newHarness(t)
	src := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token, TokenType: "Bearer"})
	h.deps.Auth = fakeAuth{client: oauth2.NewClient(ctx, src)}

	got, err := accessTokenFromAuth(ctx, h.deps)
	if err != nil {
		t.Fatalf("accessTokenFromAuth: %v", err)
	}
	if got != token {
		t.Fatalf("captured token = %q, want %q", got, token)
	}
	// The capture must short-circuit: no real network request and no output.
	if h.stdout.Len() != 0 || h.stderr.Len() != 0 {
		t.Fatalf("unexpected output: stdout=%q stderr=%q", h.stdout.String(), h.stderr.String())
	}
}

// A client whose transport is not *oauth2.Transport cannot attach a bearer
// header; the helper must fail closed (no real network, no token in the error)
// instead of silently proceeding.
func TestAccessTokenFromAuthNonOAuthTransportFailsClosed(t *testing.T) {
	const token = "SHOULD_NEVER_BE_EMITTED_12345"
	ctx := context.Background()
	h := newHarness(t)
	h.deps.Auth = fakeAuth{client: &http.Client{Transport: http.DefaultTransport}}

	got, err := accessTokenFromAuth(ctx, h.deps)
	if err == nil || got != "" {
		t.Fatalf("non-oauth transport: token=%q err=%v, want empty token and error", got, err)
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("token leaked into error: %q", err.Error())
	}
}

// Ports upstream tests/test_whoami.py: identity, scopes and expiry are printed;
// the access token itself must NEVER appear anywhere.
func TestWhoamiNeverPrintsToken(t *testing.T) {
	const token = "SUPER_SECRET_ACCESS_TOKEN_DO_NOT_PRINT_12345"
	h := newHarness(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// H-09: the token must travel in the Authorization header, never
		// in the URL query string (URLs leak into logs and proxies).
		if r.Header.Get("Authorization") != "Bearer "+token || r.URL.Query().Get("access_token") != "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_token"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"email": "dev@example.com", "audience": "aud-123",
			"expires_in": "1800", "scope": "openid https://www.googleapis.com/auth/colaboratory",
		})
	}))
	defer server.Close()

	setStreams(h)
	code := exitCodeOf(t, printWhoami(context.Background(), h.deps, "oauth2", token, server.URL))
	if code != 0 {
		t.Fatalf("exit = %d", code)
	}
	for _, want := range []string{
		"Auth provider: oauth2", "Email:         dev@example.com",
		"Audience:      aud-123", "Expires in:    30m",
		"https://www.googleapis.com/auth/colaboratory",
	} {
		if !strings.Contains(h.stdout.String(), want) {
			t.Fatalf("stdout missing %q: %q", want, h.stdout.String())
		}
	}
	combined := h.stdout.String() + h.stderr.String()
	if strings.Contains(combined, token) {
		t.Fatalf("token leaked: %q", combined)
	}
}

// Ports upstream tests/test_whoami.py (error path): tokeninfo rejections exit 1
// without echoing the response body (which may contain the token).
func TestWhoamiRejectsInvalidToken(t *testing.T) {
	const token = "SECRET_SHOULD_NOT_LEAK"
	h := newHarness(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(fmt.Sprintf(`{"error":"invalid_token","access_token":%q}`, token)))
	}))
	defer server.Close()
	setStreams(h)
	err := printWhoami(context.Background(), h.deps, "adc", token, server.URL)
	if code := exitCodeOf(t, err); code == 0 {
		t.Fatalf("invalid token exited 0: %v", err)
	}
	if strings.Contains(h.stdout.String()+h.stderr.String(), token) {
		t.Fatalf("token leaked: %q", h.stdout.String()+h.stderr.String())
	}
}

// Ports upstream tests/test_cli.py::test_test_public_api: both probes are
// reported and their results are persisted into settings.json.
func TestPublicAPIProbePersistsSettings(t *testing.T) {
	h := newHarness(t)
	code := h.run(t, "", "test-public-api")
	if code != 0 {
		t.Fatalf("exit = %d; stderr=%q", code, h.stderr.String())
	}
	for _, want := range []string{
		"Public API (colaboratory.googleapis.com): OK",
		"Tunnel API (colab.research.google.com):   OK",
	} {
		if !strings.Contains(h.stdout.String(), want) {
			t.Fatalf("stdout missing %q: %q", want, h.stdout.String())
		}
	}
	settings, err := h.deps.SettingsStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	if settings.PublicAPISupported == nil || !*settings.PublicAPISupported {
		t.Fatalf("PublicAPISupported = %v", settings.PublicAPISupported)
	}
	if settings.TunnelAPISupported == nil || !*settings.TunnelAPISupported {
		t.Fatalf("TunnelAPISupported = %v", settings.TunnelAPISupported)
	}
}

// --- Public API prerequisite diagnostics (issue #289) ---------------------
// These CLI tests fake env/filesystem/gcloud; no real gcloud is spawned and
// no GCP resource can be mutated. Issue #289 is human-in-the-loop (re-auth +
// quota project), so there is no upstream Python unit test to port.

type recordingGCloud struct {
	calls [][]string
	out   string
}

func (r *recordingGCloud) run(_ context.Context, args ...string) (string, error) {
	r.calls = append(r.calls, append([]string(nil), args...))
	return r.out, nil
}

func useFakeGCloud(t *testing.T, out string) *recordingGCloud {
	t.Helper()
	r := &recordingGCloud{out: out}
	prev := publicAPIGCloudRunner
	publicAPIGCloudRunner = r.run
	t.Cleanup(func() { publicAPIGCloudRunner = prev })
	return r
}

func assertOnlyReadOnlyGCloud(t *testing.T, r *recordingGCloud, want int) {
	t.Helper()
	if len(r.calls) != want {
		t.Fatalf("gcloud calls = %d, want %d: %v", len(r.calls), want, r.calls)
	}
	for _, args := range r.calls {
		if got := strings.Join(args, " "); got != "config get-value quota/project" {
			t.Fatalf("gcloud args = %q; must be the read-only quota/project probe", got)
		}
	}
}

// TestPublicAPIProbeAddsStderrDiagnostics pins requirement (a) at the CLI:
// reachability results stay on stdout, the actionable quota-project hint is a
// [colab] diagnostic on stderr, and gcloud is only ever asked to read config.
func TestPublicAPIProbeAddsStderrDiagnostics(t *testing.T) {
	t.Setenv("GOOGLE_CLOUD_QUOTA_PROJECT", "")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("COLAB_SCOPES", "full")
	gc := useFakeGCloud(t, "(unset)\n")

	h := newHarness(t)
	code := h.run(t, "", "test-public-api")
	if code != 0 {
		t.Fatalf("exit = %d; stderr=%q", code, h.stderr.String())
	}
	for _, want := range []string{
		"Public API (colaboratory.googleapis.com): OK",
		"Tunnel API (colab.research.google.com):   OK",
	} {
		if !strings.Contains(h.stdout.String(), want) {
			t.Fatalf("stdout result changed/missing %q: %q", want, h.stdout.String())
		}
	}
	if strings.Contains(h.stdout.String(), "[colab]") {
		t.Fatalf("diagnostic leaked into stdout: %q", h.stdout.String())
	}
	stderr := h.stderr.String()
	for _, want := range []string{"[colab]", "quota", "GOOGLE_CLOUD_QUOTA_PROJECT", "maintainer"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr missing %q: %q", want, stderr)
		}
	}
	assertOnlyReadOnlyGCloud(t, gc, 1)
}

// TestPublicAPIProbeDetectsQuotaProjectAndReconsent pins requirement (b) plus
// the re-consent note on stderr, while proving ADC credential material is
// never printed and no gcloud process is needed when a local signal exists.
func TestPublicAPIProbeDetectsQuotaProjectAndReconsent(t *testing.T) {
	dir := t.TempDir()
	adc := filepath.Join(dir, "application_default_credentials.json")
	const tokenCanary = "PLANTED_CLI_REFRESH_TOKEN_DO_NOT_PRINT"
	if err := os.WriteFile(adc, []byte(`{"quota_project_id":"cli-project","refresh_token":"`+tokenCanary+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("GOOGLE_CLOUD_QUOTA_PROJECT", "")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adc)
	t.Setenv("COLAB_AUTH", "oauth2")
	t.Setenv("COLAB_SCOPES", "minimal")
	gc := useFakeGCloud(t, "unused\n")

	h := newHarness(t)
	code := h.run(t, "", "test-public-api")
	if code != 0 {
		t.Fatalf("exit = %d; stderr=%q", code, h.stderr.String())
	}
	for _, want := range []string{
		"Public API (colaboratory.googleapis.com): OK",
		"Tunnel API (colab.research.google.com):   OK",
	} {
		if !strings.Contains(h.stdout.String(), want) {
			t.Fatalf("stdout result changed/missing %q: %q", want, h.stdout.String())
		}
	}
	stderr := h.stderr.String()
	for _, want := range []string{"detected via adc:quota_project_id", "re-consent"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr missing %q: %q", want, stderr)
		}
	}
	if strings.Contains(h.stdout.String()+stderr, tokenCanary) {
		t.Fatalf("token leaked: %q", h.stdout.String()+stderr)
	}
	if strings.Contains(h.stdout.String()+stderr, "cli-project") {
		t.Fatalf("quota project value should not be echoed: %q", h.stdout.String()+stderr)
	}
	assertOnlyReadOnlyGCloud(t, gc, 0)
}

// Ports upstream tests/test_readme.py / tests/test_cli.py (utility cases): the
// bundled, honest documentation is printed by all four aliases.
func TestReadmeAndSkillAliases(t *testing.T) {
	for _, name := range []string{"readme", "README", "skill", "SKILL"} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			code := h.run(t, "", name)
			if code != 0 {
				t.Fatalf("exit = %d; stderr=%q", code, h.stderr.String())
			}
			if !strings.Contains(h.stdout.String(), "golab") {
				t.Fatalf("output = %q", h.stdout.String())
			}
		})
	}
}
