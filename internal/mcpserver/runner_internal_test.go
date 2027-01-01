package mcpserver

import (
	"context"
	"errors"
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

// MCP-01 (unit): decodeEvents must forward a native JSON document that has no
// agentout "events" key instead of silently dropping it, while still
// rejecting non-JSON output and still honouring agentout framing and error
// events.
func TestDecodeEventsForwardsRawJSONWithoutEventsKey(t *testing.T) {
	raw := []byte(`  {"path":"/tmp/sessions.json","would_write":true}  `)
	text, err := decodeEvents(raw)
	if err != nil {
		t.Fatalf("decodeEvents: %v", err)
	}
	if strings.TrimSpace(text) != strings.TrimSpace(string(raw)) {
		t.Fatalf("pass-through text = %q, want the raw document", text)
	}
	arr := []byte(`["a",{"b":1}]`)
	if text, err = decodeEvents(arr); err != nil || strings.TrimSpace(text) != string(arr) {
		t.Fatalf("array pass-through = %q, %v", text, err)
	}
	// compat/audit/doctor documents carry their OWN top-level schema; that
	// must not be mistaken for a foreign agentout schema.
	own := []byte(`{"schema":"golab/audit/1","token_store":{"tier":"keyring"}}`)
	if text, err = decodeEvents(own); err != nil || strings.TrimSpace(text) != string(own) {
		t.Fatalf("own-schema pass-through = %q, %v", text, err)
	}
	if text, err = decodeEvents([]byte(`  `)); err != nil || text != "" {
		t.Fatalf("empty stdout = %q, %v", text, err)
	}
}

func TestDecodeEventsStillRejectsNonJSON(t *testing.T) {
	if _, err := decodeEvents([]byte("not json at all")); err == nil {
		t.Fatal("non-JSON stdout accepted as pass-through")
	} else {
		var malformed *malformedOutputError
		if !errors.As(err, &malformed) {
			t.Fatalf("non-JSON stdout error = %T, want malformedOutputError", err)
		}
	}
}

func TestDecodeEventsStillHonoursAgentoutFraming(t *testing.T) {
	// A framed document with zero events is NOT a pass-through: schema is set.
	text, err := decodeEvents([]byte(`{"schema":"golab/1","events":[]}`))
	if err != nil || text != "" {
		t.Fatalf("framed empty doc = %q, %v", text, err)
	}
	text, err = decodeEvents([]byte(`{"schema":"golab/1","events":[{"type":"output","text":"hi"}]}`))
	if err != nil || text != "hi" {
		t.Fatalf("framed doc = %q, %v", text, err)
	}
	_, err = decodeEvents([]byte(`{"schema":"golab/1","events":[{"type":"error","text":"bad"}]}`))
	var ae *AgentError
	if !errors.As(err, &ae) {
		t.Fatalf("error event = %v, want AgentError", err)
	}
	if _, err := decodeEvents([]byte(`{"schema":"other/1","events":[]}`)); err == nil {
		t.Fatal("foreign schema accepted")
	}
}
