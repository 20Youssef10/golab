package auditsec

import (
	"context"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
)

// H-09: audit must use Lstat (a symlink's own mode is reported, the target
// is not followed) and must include known_hosts.json and accounts.json in
// its path/mode inventory.
func TestWave1AuditIncludesKnownHostsAndAccounts(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("mode findings are disabled on Windows")
	}
	cfg, _ := fixture(t)
	cfg.KnownHostsPath = filepath.Join(cfg.ConfigDir, "known_hosts.json")
	cfg.AccountsPath = filepath.Join(cfg.ConfigDir, "accounts.json")
	writeFile(t, cfg.KnownHostsPath, `{"example.com":{}}`, 0o644)
	writeFile(t, cfg.AccountsPath, `{"version":1}`, 0o644)

	rep, err := Audit(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, f := range rep.Findings {
		ids[f.ID] = true
	}
	for _, id := range []string{"ssh.known-hosts.mode", "state.accounts.mode"} {
		if !ids[id] {
			t.Errorf("missing finding %q (got %v)", id, ids)
		}
	}
	names := map[string]string{}
	for _, p := range rep.Paths {
		names[p.Name] = p.Path
	}
	if names["known_hosts"] != cfg.KnownHostsPath {
		t.Errorf("known_hosts path = %q, want %q", names["known_hosts"], cfg.KnownHostsPath)
	}
	if names["accounts"] != cfg.AccountsPath {
		t.Errorf("accounts path = %q, want %q", names["accounts"], cfg.AccountsPath)
	}
}

func TestWave1AuditLstatDoesNotFollowSymlink(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("symlink creation requires privilege on Windows")
	}
	cfg, _ := fixture(t)
	target := filepath.Join(cfg.ConfigDir, "real-sessions.json")
	writeFile(t, target, `{"s1":{"name":"s1","token":"t","url":"","endpoint":"e"}}`, 0o600)
	if err := os.Symlink(target, cfg.SessionsPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	rep, err := Audit(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range rep.Paths {
		if p.Name == "sessions" && p.Mode == "0600" {
			t.Fatalf("sessions mode reported via Stat (target 0600) instead of Lstat (link): %+v", p)
		}
	}
}

// H-09: the sensitive-key scan must cover the same credential keys as
// logx.freeFormPatterns (x-colab-ssh-token, x-goog-api-key, auth_code, ...).
func TestWave1AuditSensitiveKeyCoverage(t *testing.T) {
	cfg, _ := fixture(t)
	raw := `{"s1":{"name":"s1","token":"t","url":"","endpoint":"e",` +
		`"x-goog-colab-token":"CANARYAAAA1111","x-colab-token":"CANARYBBBB2222",` +
		`"x-colab-ssh-token":"CANARYCCCC3333","auth_code":"CANARYDDDD4444",` +
		`"x-goog-api-key":"CANARYEEEE5555"}}`
	writeFile(t, cfg.SessionsPath, raw+"\n", 0o600)
	rep, err := Audit(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	var detail string
	for _, f := range rep.Findings {
		if f.ID == "state.sensitive-key" {
			detail = f.Detail
		}
	}
	if detail == "" {
		t.Fatalf("no state.sensitive-key finding: %+v", rep.Findings)
	}
	for _, key := range []string{"x-goog-colab-token", "x-colab-token", "x-colab-ssh-token", "auth_code", "x-goog-api-key"} {
		if !strings.Contains(detail, key) {
			t.Errorf("sensitive-key detail missing %q: %q", key, detail)
		}
	}
	for _, canary := range []string{"CANARYAAAA1111", "CANARYBBBB2222", "CANARYCCCC3333", "CANARYDDDD4444", "CANARYEEEE5555"} {
		if strings.Contains(detail, canary) {
			t.Errorf("sensitive-key detail leaked value %q", canary)
		}
	}
}
