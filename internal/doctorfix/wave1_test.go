package doctorfix

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// H-09: POSIX chmod advice must be skipped on Windows (ACLs apply there);
// proposing chmod 600 for every file is a false positive on Windows.
func TestWave1InspectSkipsChmodOnWindows(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{
		ConfigDir:       dir,
		SessionsPath:    filepath.Join(dir, "sessions.json"),
		SettingsPath:    filepath.Join(dir, "settings.json"),
		OAuthTokenPath:  filepath.Join(dir, "oauth_token.json"),
		LegacyTokenPath: filepath.Join(dir, "token.json"),
		KnownHostsPath:  filepath.Join(dir, "known_hosts.json"),
		AccountsPath:    filepath.Join(dir, "accounts.json"),
	}
	for _, p := range []string{cfg.SessionsPath, cfg.SettingsPath, cfg.OAuthTokenPath} {
		if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fs := DefaultFS()
	fs.GOOS = "windows"
	fixes, err := Inspect(context.Background(), cfg, fs)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fixes {
		if f.Kind == "chmod" {
			t.Fatalf("chmod fix proposed on Windows: %+v", f)
		}
	}
}

// H-09: stale-lock checks must cover every state file that takes a lock,
// including accounts.json and the OAuth token file — not only
// sessions/settings/known_hosts.
func TestWave1InspectChecksAccountsAndTokenLocks(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{
		ConfigDir:       dir,
		SessionsPath:    filepath.Join(dir, "sessions.json"),
		SettingsPath:    filepath.Join(dir, "settings.json"),
		OAuthTokenPath:  filepath.Join(dir, "oauth_token.json"),
		LegacyTokenPath: filepath.Join(dir, "token.json"),
		KnownHostsPath:  filepath.Join(dir, "known_hosts.json"),
		AccountsPath:    filepath.Join(dir, "accounts.json"),
	}
	if err := os.WriteFile(cfg.AccountsPath, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-72 * time.Hour)
	for _, base := range []string{cfg.AccountsPath, cfg.OAuthTokenPath} {
		lock := base + ".lock"
		if err := os.WriteFile(lock, []byte(""), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(lock, old, old); err != nil {
			t.Fatal(err)
		}
	}
	fixes, err := Inspect(context.Background(), cfg, DefaultFS())
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, f := range fixes {
		if f.Kind == "stale-lock" {
			found[f.Path] = true
		}
	}
	for _, want := range []string{cfg.AccountsPath + ".lock", cfg.OAuthTokenPath + ".lock"} {
		if !found[want] {
			t.Errorf("no stale-lock fix for %q (fixes: %+v)", want, fixes)
		}
	}

}
