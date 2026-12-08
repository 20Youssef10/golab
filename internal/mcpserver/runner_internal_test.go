package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
