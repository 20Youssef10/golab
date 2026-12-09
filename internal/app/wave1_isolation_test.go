package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/20Youssef10/golab/internal/account"
)

// H-07: named accounts must get an isolated SettingsStore (per-account
// default_session) and an isolated history directory (history/<account>/).
// The default account keeps the legacy flat layout.
func TestWave1AppNewIsolatesSettingsAndHistoryPerAccount(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COLAB_SESSIONS_FILE", "")
	t.Setenv("GOLAB_ACCOUNT", "")
	reg, err := account.New(filepath.Join(dir, account.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(account.Profile{Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetActive("alice"); err != nil {
		t.Fatal(err)
	}
	d, err := New(context.Background(), Config{ConfigDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := d.SettingsStore.Path(), filepath.Join(dir, "settings_alice.json"); got != want {
		t.Errorf("settings path = %q, want %q", got, want)
	}
	if got, want := d.HistoryDir, filepath.Join(dir, "history", "alice"); got != want {
		t.Errorf("history dir = %q, want %q", got, want)
	}
	if got, want := d.Store.Path(), filepath.Join(dir, "sessions_alice.json"); got != want {
		t.Errorf("sessions path = %q, want %q", got, want)
	}
}

func TestWave1AppNewDefaultAccountKeepsLegacyLayout(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COLAB_SESSIONS_FILE", "")
	t.Setenv("GOLAB_ACCOUNT", "")
	d, err := New(context.Background(), Config{ConfigDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := d.SettingsStore.Path(), filepath.Join(dir, "settings.json"); got != want {
		t.Errorf("settings path = %q, want %q", got, want)
	}
	if got, want := d.HistoryDir, filepath.Join(dir, "history"); got != want {
		t.Errorf("history dir = %q, want %q", got, want)
	}
}

// H-07/P3-9: SetStreams must actually re-point the auth provider's
// streams — not merely expose the interface. The provider is driven
// through its real remote-consent prompt against a rejecting loopback
// token endpoint: the prompt must land in the injected stdout writer
// (no PromptWriter is configured here, so the prompt follows stdout),
// the code must be read from the injected stdin, and nothing of the
// prompt may reach the injected stderr. A distinctive account name keeps
// the real-keyring tier away from any credential a developer may hold.
func TestWave1AppSetStreamsPropagatesToAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"invalid_grant"}`)
	}))
	defer srv.Close()

	dir := t.TempDir()
	t.Setenv("COLAB_SESSIONS_FILE", "")
	t.Setenv("GOLAB_ACCOUNT", "")
	reg, err := account.New(filepath.Join(dir, account.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(account.Profile{Name: "promptprobe"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetActive("promptprobe"); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "client-oauth-config.json")
	cfgBody := fmt.Sprintf(`{"installed":{"client_id":"test-client","client_secret":"test-secret","auth_uri":"https://accounts.google.com/o/oauth2/auth","token_uri":%q}}`, srv.URL)
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := New(context.Background(), Config{ConfigDir: dir, ClientOAuthConfigPath: cfgPath})
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut strings.Builder
	d.SetStreams(strings.NewReader("test-code\n"), &out, &errOut)
	if _, err := d.Auth.HTTPClient(context.Background(), nil); err == nil {
		t.Fatal("HTTPClient unexpectedly succeeded against the rejecting token endpoint")
	}
	if !strings.Contains(out.String(), "Enter the authorization code:") {
		t.Fatalf("prompt did not reach the injected stdout writer: stdout=%q stderr=%q", out.String(), errOut.String())
	}
	if strings.Contains(errOut.String(), "Enter the authorization code:") {
		t.Fatalf("prompt leaked into the injected stderr writer: %q", errOut.String())
	}
}
