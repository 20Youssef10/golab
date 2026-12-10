package mcpserver

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withExecutable swaps the executable-path seam for the duration of a test.
func withExecutable(t *testing.T, path string, err error) {
	t.Helper()
	orig := executablePath
	executablePath = func() (string, error) { return path, err }
	t.Cleanup(func() { executablePath = orig })
}

func writeEmpty(t *testing.T, p string) {
	t.Helper()
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultGolabBinSiblingLogic(t *testing.T) {
	t.Run("plain golab name returns itself", func(t *testing.T) {
		dir := t.TempDir()
		exe := filepath.Join(dir, "golab")
		writeEmpty(t, exe)
		withExecutable(t, exe, nil)
		if got := DefaultGolabBin(); got != exe {
			t.Errorf("got %q, want %q", got, exe)
		}
	})

	t.Run("golab-mcp name prefers sibling golab", func(t *testing.T) {
		dir := t.TempDir()
		exe := filepath.Join(dir, "golab-mcp")
		writeEmpty(t, exe)
		sibling := filepath.Join(dir, "golab")
		writeEmpty(t, sibling)
		withExecutable(t, exe, nil)
		if got := DefaultGolabBin(); got != sibling {
			t.Errorf("got %q, want sibling %q", got, sibling)
		}
	})

	t.Run("golab-mcp.exe prefers sibling golab.exe", func(t *testing.T) {
		dir := t.TempDir()
		exe := filepath.Join(dir, "golab-mcp.exe")
		writeEmpty(t, exe)
		sibling := filepath.Join(dir, "golab.exe")
		writeEmpty(t, sibling)
		withExecutable(t, exe, nil)
		if got := DefaultGolabBin(); got != sibling {
			t.Errorf("got %q, want sibling %q", got, sibling)
		}
	})

	t.Run("golab-mcp name without sibling returns itself", func(t *testing.T) {
		sub := t.TempDir()
		exe := filepath.Join(sub, "golab-mcp")
		writeEmpty(t, exe)
		withExecutable(t, exe, nil)
		if got := DefaultGolabBin(); got != exe {
			t.Errorf("got %q, want merged binary itself %q", got, exe)
		}
	})

	t.Run("executable error falls back to golab on PATH", func(t *testing.T) {
		withExecutable(t, "", errors.New("boom"))
		if got := DefaultGolabBin(); got != "golab" {
			t.Errorf("got %q, want golab", got)
		}
	})
}

func TestLegacyDefaultGolabBin(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "golab-mcp")
	writeEmpty(t, exe)
	withExecutable(t, exe, nil)
	if got := legacyDefaultGolabBin(); got != "golab" {
		t.Errorf("no sibling: got %q, want PATH golab", got)
	}
	sibling := filepath.Join(dir, "golab")
	writeEmpty(t, sibling)
	if got := legacyDefaultGolabBin(); got != sibling {
		t.Errorf("with sibling: got %q, want %q", got, sibling)
	}
}

// B-08 (WS4 F-01): the MCP auth token is env-only; there is no explicit
// (flag) source any more.
func TestResolveAuthToken(t *testing.T) {
	t.Setenv("GOLAB_MCP_AUTH_TOKEN", " env-token ")
	if got := resolveAuthToken(); got != "env-token" {
		t.Errorf("env token: got %q, want trimmed %q", got, "env-token")
	}
	t.Setenv("GOLAB_MCP_AUTH_TOKEN", "   ")
	if got := resolveAuthToken(); got != "" {
		t.Errorf("blank env: got %q, want empty", got)
	}
	t.Setenv("GOLAB_MCP_AUTH_TOKEN", "")
	if got := resolveAuthToken(); got != "" {
		t.Errorf("no env: got %q, want empty", got)
	}
}

// Item E: a token-authenticated non-loopback bind must still warn that the
// token travels over plaintext HTTP (previously the warning fired only for
// tokenless binds). Loopback with a token stays silent; tokenless binds
// keep the original warning; the token-required refusal is unchanged
// (covered by TestHTTPWildcardRefusal in mcpserver_test.go).
func TestHTTPBindWarning(t *testing.T) {
	for _, tc := range []struct {
		name  string
		addr  string
		token string
		want  string // substring; "" means no warning
	}{
		{"token-set specific LAN address warns", "192.0.2.10:8080", "tok", "plaintext HTTP"},
		{"token-set wildcard warns", "0.0.0.0:8080", "tok", "plaintext HTTP"},
		{"token-set loopback silent", "127.0.0.1:8080", "tok", ""},
		{"token-set localhost silent", "localhost:8080", "tok", ""},
		{"tokenless loopback warns no-token", "127.0.0.1:8080", "", "no auth token"},
		{"tokenless LAN warns no-token", "192.0.2.10:8080", "", "no auth token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := httpBindWarning(tc.addr, tc.token)
			if tc.want == "" {
				if got != "" {
					t.Fatalf("httpBindWarning(%q, token=%q) = %q; want no warning", tc.addr, tc.token, got)
				}
				return
			}
			if !strings.Contains(got, tc.want) {
				t.Fatalf("httpBindWarning(%q, token=%q) = %q; want it to contain %q", tc.addr, tc.token, got, tc.want)
			}
		})
	}
}

func TestNewRunnerDefaultUnchanged(t *testing.T) {
	// Library callers (NewServer with an empty Config.GolabBin) keep the
	// historical PATH default; only the embedded serve path resolves the
	// current executable (see RunServe).
	if got := NewRunner("").bin; got != "golab" {
		t.Errorf("empty bin: got %q, want golab", got)
	}
	if got := NewRunner("  ").bin; got != "golab" {
		t.Errorf("blank bin: got %q, want golab", got)
	}
	if got := NewRunner("/opt/golab").bin; got != "/opt/golab" {
		t.Errorf("explicit bin: got %q", got)
	}
}
