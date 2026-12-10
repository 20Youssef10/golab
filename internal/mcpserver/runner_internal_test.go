package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Item F: the golab child process inherits this process's environment
// EXCEPT GOLAB_MCP_AUTH_TOKEN — the MCP server's own bearer token must
// never reach the subprocess (or a substituted binary it might exec).
func TestRunnerSubprocessEnvScrubsMCPToken(t *testing.T) {
	const canary = "mcp-token-canary-DO-NOT-LEAK"
	t.Setenv("GOLAB_MCP_AUTH_TOKEN", canary)
	t.Setenv("COLAB_KEEP_ME_FOR_CHILD", "present")

	r := NewRunner("golab")
	cmd := r.buildCmd(context.Background(), "golab", invocation{command: "sessions"}, "json")
	if cmd.Env == nil {
		t.Fatal("child env is nil; want the filtered process environment")
	}
	for _, kv := range cmd.Env {
		key, _, _ := strings.Cut(kv, "=")
		if strings.EqualFold(key, "GOLAB_MCP_AUTH_TOKEN") {
			t.Fatalf("child env carries the MCP token key: %q", kv)
		}
		if strings.Contains(kv, canary) {
			t.Fatalf("child env leaks the MCP token value: %q", kv)
		}
	}
	found := false
	for _, kv := range cmd.Env {
		if kv == "COLAB_KEEP_ME_FOR_CHILD=present" {
			found = true
		}
	}
	if !found {
		t.Fatal("child env lost an unrelated variable; want pass-through of everything except the MCP token")
	}
}

// C13: RunWithProgress streams --output ndjson line-by-line and forwards
// each event text to the progress callback in order.
func TestRunnerStreamingProgress(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GO_GOLAB_FAKE", "1")
	log := filepath.Join(t.TempDir(), "argv.log")
	t.Setenv("FAKE_GOLAB_LOG", log)
	t.Setenv("FAKE_GOLAB_MODE", "ndjson")
	r := NewRunner(exe)
	var progressed []string
	out, err := r.RunWithProgress(context.Background(), "colab_sessions", invocation{command: "sessions"}, func(text string) {
		progressed = append(progressed, text)
	})
	if err != nil {
		t.Fatalf("streaming run: %v", err)
	}
	if len(progressed) != 3 {
		t.Fatalf("progress events = %v", progressed)
	}
	if !strings.Contains(out.Output, "one") || !strings.Contains(out.Output, "three") {
		t.Fatalf("output = %q", out.Output)
	}
	argv, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(argv), "--output ndjson") {
		t.Fatalf("argv: %q", argv)
	}
}
