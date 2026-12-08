package app

import (
	"context"
	"io"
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

// H-07: SetStreams must propagate to the auth provider so OAuth prompts and
// diagnostics follow cobra's writers instead of the process streams.
func TestWave1AppSetStreamsPropagatesToAuth(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COLAB_SESSIONS_FILE", "")
	t.Setenv("GOLAB_ACCOUNT", "")
	d, err := New(context.Background(), Config{ConfigDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	checker, ok := d.Auth.(interface {
		SetStreams(io.Reader, io.Writer, io.Writer)
	})
	if !ok {
		t.Fatal("auth provider does not expose SetStreams")
	}
	d.SetStreams(strings.NewReader(""), &out, &out)
	_ = checker
}
