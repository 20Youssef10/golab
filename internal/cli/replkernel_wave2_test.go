package cli

// Wave-2 (AUDIT-05 H-09 item 6): replKernel must not drop []byte Data values
// from its result loop (the OnOutput hook already converts them), and the
// code/outputs it writes to the history JSONL must be sanitised — terminal
// escape payloads and stray control bytes from the kernel must not be
// persisted verbatim. The returned result keeps its display values; only the
// history copy is sanitised, and the event schema (code/outputs keys) is
// unchanged.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/20Youssef10/golab/internal/repl"
	"github.com/20Youssef10/golab/internal/runtime"
)

// wave2StubKernel is a minimal runtime.Kernel returning fixed outputs. It
// also drives OnOutput so hook conversion is exercised alongside the result
// loop conversion.
type wave2StubKernel struct {
	outputs []runtime.Output
}

func (k *wave2StubKernel) ID() string                      { return "kernel-1" }
func (k *wave2StubKernel) SessionID() string               { return "session-1" }
func (k *wave2StubKernel) Restart(context.Context) error   { return nil }
func (k *wave2StubKernel) Interrupt(context.Context) error { return nil }
func (k *wave2StubKernel) Shutdown(context.Context) error  { return nil }
func (k *wave2StubKernel) Close() error                    { return nil }
func (k *wave2StubKernel) SendColabReply(context.Context, runtime.Request, any) error {
	return nil
}
func (k *wave2StubKernel) Resume(_ context.Context, _ string, _ runtime.ExecOptions) (*runtime.Result, error) {
	return &runtime.Result{Outputs: k.outputs}, nil
}
func (k *wave2StubKernel) Execute(_ context.Context, _ string, opts runtime.ExecOptions) (*runtime.Result, error) {
	if opts.OnOutput != nil {
		for _, o := range k.outputs {
			opts.OnOutput(o)
		}
	}
	return &runtime.Result{Outputs: k.outputs}, nil
}

func TestWave2ReplKernelBytesDataAndHistorySanitisation(t *testing.T) {
	h := newHarness(t)
	const evilOSC = "\x1b]8;;http://evil.example\x07"
	dirtyText := "before " + evilOSC + "link\x1b]8;;\x07\x1b[2K after\x00\x07\n"
	outs := []runtime.Output{
		{
			OutputType: "stream", Name: "stdout", Text: dirtyText,
		},
		{
			OutputType: "display_data",
			Data: map[string]any{
				"text/plain": []byte("bytes value"),
				"text/html":  "<b>x</b>" + evilOSC + "y",
			},
		},
		{
			OutputType: "error", EName: "ValueError" + evilOSC,
			EValue:    "bad\x00value",
			Traceback: []string{"tb\x1b[2K line", "second\x07 line"},
		},
	}
	rk := &replKernel{kernel: &wave2StubKernel{outputs: outs}, d: h.deps, name: "s1"}

	var hooked []repl.Output
	code := "print('x')\x00" + evilOSC + "\n"
	res, err := rk.Execute(context.Background(), code, repl.ExecOptions{
		OutputHook: func(o repl.Output) { hooked = append(hooked, o) },
	})
	if err != nil {
		t.Fatal(err)
	}

	// The result loop must convert []byte exactly like OnOutput does: the
	// display_data bundle keeps both entries instead of silently dropping
	// the []byte one.
	if len(res.Outputs) != len(outs) {
		t.Fatalf("result outputs = %d, want %d", len(res.Outputs), len(outs))
	}
	if got := res.Outputs[1].Data["text/plain"]; got != "bytes value" {
		t.Fatalf("result []byte data = %q, want %q (full: %v)", got, "bytes value", res.Outputs[1].Data)
	}
	if len(hooked) != len(outs) || hooked[1].Data["text/plain"] != "bytes value" {
		t.Fatalf("hook outputs = %+v", hooked)
	}

	// The history event keeps the schema (execution with code/outputs) but
	// the persisted strings carry no OSC payloads or stray C0 controls.
	raw, err := os.ReadFile(filepath.Join(h.dir, "s1.jsonl"))
	if err != nil {
		t.Fatalf("history file: %v", err)
	}
	if strings.Contains(string(raw), "evil.example") {
		t.Fatalf("OSC payload persisted to history: %s", raw)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) == 0 {
		t.Fatal("no history events written")
	}
	var event map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &event); err != nil {
		t.Fatalf("history line is not JSON: %v (%s)", err, lines[len(lines)-1])
	}
	if event["event_type"] != "execution" {
		t.Fatalf("event_type = %v", event["event_type"])
	}
	histCode, _ := event["code"].(string)
	for _, bad := range []string{"evil.example", "\x00", "\x1b]8", "\x1b[2K"} {
		if strings.Contains(histCode, bad) {
			t.Fatalf("history code %q still contains %q", histCode, bad)
		}
	}
	if !strings.Contains(histCode, "print('x')") {
		t.Fatalf("history code lost the legitimate text: %q", histCode)
	}
	histOuts, _ := event["outputs"].([]any)
	if len(histOuts) != len(outs) {
		t.Fatalf("history outputs = %v, want %d entries", event["outputs"], len(outs))
	}
	histJSON, _ := json.Marshal(histOuts)
	for _, bad := range []string{"evil.example", "\u0000", "\u0007", "\u001b]8", "\u001b[2K"} {
		if strings.Contains(string(histJSON), bad) {
			t.Fatalf("history outputs still contain %q: %s", bad, histJSON)
		}
	}
	// Sanitised text keeps its legitimate content.
	if !strings.Contains(string(histJSON), "before") || !strings.Contains(string(histJSON), "bytes value") {
		t.Fatalf("history outputs lost legitimate text: %s", histJSON)
	}
}
