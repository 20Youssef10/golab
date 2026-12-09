package mcpserver

import (
	"errors"
	"os"
	"path/filepath"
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
