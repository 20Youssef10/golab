package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/20Youssef10/golab/internal/agentout"
	"github.com/20Youssef10/golab/internal/testutil/fakekernel"
	"github.com/20Youssef10/golab/internal/update"
	"github.com/20Youssef10/golab/internal/vmstat"
)

// A1: under --output json, exec --json emits ONE cells document (root
// pass-through gives raw stdout; the command must not fall back to ndjson
// lines nor double-wrap via events).
func TestExecJSONUnderOutputJSONSingleDocument(t *testing.T) {
	h := newHarness(t)
	h.putSession(t, "s1")
	h.kernel.Script(fakekernel.Status("idle"), fakekernel.Reply("ok", nil))
	h.kernel.Script(fakekernel.Stream("stdout", "hi\n"), fakekernel.Status("idle"), fakekernel.Reply("ok", nil))
	if code := h.run(t, "print(1)\n", "--output", "json", "exec", "-s", "s1", "--json"); code != 0 {
		t.Fatalf("exit=%d stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
	}
	var doc struct {
		Schema string           `json:"schema"`
		Cells  []map[string]any `json:"cells"`
		Events []map[string]any `json:"events"`
	}
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		t.Fatalf("not a single JSON document: %v: %q", err, h.stdout.String())
	}
	if doc.Schema != agentout.Schema || len(doc.Cells) != 1 || len(doc.Events) != 0 {
		t.Fatalf("doc = %+v raw=%q", doc, h.stdout.String())
	}
	if doc.Cells[0]["stdout"] != "hi\n" {
		t.Fatalf("cell = %v", doc.Cells[0])
	}
}

// A1: under --output ndjson, exec --json forwards cell records as golab/1
// ndjson events (the MCP runner framing); each line is one event whose text
// is the cell JSON.
func TestExecJSONUnderOutputNDJSONEvents(t *testing.T) {
	h := newHarness(t)
	h.putSession(t, "s1")
	h.kernel.Script(fakekernel.Status("idle"), fakekernel.Reply("ok", nil))
	h.kernel.Script(fakekernel.Stream("stdout", "hi\n"), fakekernel.Status("idle"), fakekernel.Reply("ok", nil))
	if code := h.run(t, "print(1)\n", "--output", "ndjson", "exec", "-s", "s1", "--json"); code != 0 {
		t.Fatalf("exit=%d stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
	}
	lines := strings.Split(strings.TrimSpace(h.stdout.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("lines=%d %q", len(lines), h.stdout.String())
	}
	var ev agentout.Event
	if err := json.Unmarshal([]byte(lines[0]), &ev); err != nil {
		t.Fatalf("event: %v", err)
	}
	if ev.Schema != agentout.Schema || ev.Type != "output" {
		t.Fatalf("event = %+v", ev)
	}
	var cell map[string]any
	if err := json.Unmarshal([]byte(ev.Text), &cell); err != nil {
		t.Fatalf("event text not cell json: %v %q", err, ev.Text)
	}
	if cell["stdout"] != "hi\n" {
		t.Fatalf("cell = %v", cell)
	}
}

// A1 (run parity): run --json under --output json is also one cells document.
func TestRunJSONUnderOutputJSONSingleDocument(t *testing.T) {
	h := newHarness(t)
	h.kernel.Script(fakekernel.Status("idle"), fakekernel.Reply("ok", nil))
	h.kernel.Script(fakekernel.Stream("stdout", "hello\n"), fakekernel.Status("idle"), fakekernel.Reply("ok", nil))
	script := writeRunParityScript(t, "print('hello')\n")
	if code := h.run(t, "", "--output", "json", "run", "--json", script); code != 0 {
		t.Fatalf("exit=%d stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
	}
	var doc struct {
		Schema string           `json:"schema"`
		Cells  []map[string]any `json:"cells"`
	}
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		t.Fatalf("not single doc: %v %q", err, h.stdout.String())
	}
	if len(doc.Cells) != 1 || doc.Cells[0]["stdout"] != "hello\n" {
		t.Fatalf("doc = %+v", doc)
	}
}

// A2: tail -f threads a truncated poll's resume offset into the next poll
// instead of jumping to the reported file size.
func TestTailFollowTruncatedRePollsFromResumeOffset(t *testing.T) {
	h := newHarness(t)
	h.putSession(t, "s1")
	h.kernel.Script(statusIdle(), replyOK()) // prelude
	// initial
	h.kernel.Script(vmEnvelopeStream(vmstat.TailResult{Offset: 0, Chunk: "", Exists: true}), statusIdle(), replyOK())
	// follow poll 1: truncated at 1MiB+100
	h.kernel.Script(vmEnvelopeStream(vmstat.TailResult{Offset: 100 + 1048576, Chunk: "burst\n", Exists: true, Truncated: true}), statusIdle(), replyOK())
	// follow poll 2+
	for i := 0; i < 40; i++ {
		h.kernel.Script(vmEnvelopeStream(vmstat.TailResult{Offset: 100 + 1048576 + 7, Chunk: "rest\n", Exists: true}), statusIdle(), replyOK())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	code := h.runCtx(ctx, "", "tail", "-s", "s1", "app.log", "-f", "--interval", "50ms")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
	}
	execs := h.kernel.Executions()
	// executions: 0=prelude,1=initial,2=follow1,3=follow2,...
	if len(execs) < 4 {
		t.Fatalf("executions = %d", len(execs))
	}
	if !strings.Contains(execs[3].Code, `"offset":1048676`) && !strings.Contains(execs[3].Code, `\"offset\":1048676`) {
		t.Fatalf("second follow poll did not resume at truncated offset: %s", execs[3].Code)
	}
}

// A3: update's primary result lines both go to stdout without a [colab]
// prefix (agentout contract: program output -> stdout; [colab] diagnostics
// -> stderr). "Installed version" stays a [colab] diagnostic on stderr.
func TestUpdateStreamConsistency(t *testing.T) {
	h := newHarness(t)
	setStreams(h)
	cfg := update.Config{Owner: "o", Repo: "r", CurrentVersion: "1.0.0", Enabled: true}
	if err := applyUpdate(context.Background(), h.deps, cfg, nil, false, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.stdout.String(), "Colab CLI is up to date (version: 1.0.0).") {
		t.Fatalf("up-to-date not on stdout: stdout=%q stderr=%q", h.stdout.String(), h.stderr.String())
	}
	if strings.Contains(h.stderr.String(), "is up to date") || strings.Contains(h.stdout.String(), "[colab]") {
		t.Fatalf("inconsistent streams: stdout=%q stderr=%q", h.stdout.String(), h.stderr.String())
	}
}
