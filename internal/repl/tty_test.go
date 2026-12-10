package repl

// Ports of upstream tests/test_repl.py::test_cli_repl_interactive,
// ::test_repl_run_quit_aliases, ::test_repl_run_misc_inputs,
// ::test_repl_run_exceptions, ::test_repl_key_bindings and
// ::test_repl_run_executes_code. TTY behaviour is mocked with the
// COLAB_TEST_TTY / COLAB_TEST_STDIN_TTY hooks from internal/platform; no real
// TTY is ever required.

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/term"
)

func drainEvents(ch <-chan editorEvent) []editorEvent {
	var out []editorEvent
	for ev := range ch {
		out = append(out, ev)
	}
	return out
}

func TestTTYMockingNeverBlocks(t *testing.T) {
	t.Setenv("COLAB_TEST_TTY", "0")
	t.Setenv("COLAB_TEST_STDIN_TTY", "0")
	var out, errOut bytes.Buffer
	f, err := NewTTY(strings.NewReader("print(1)\n/quit\n"), &out, &errOut)
	if err != nil {
		t.Fatalf("NewTTY: %v", err)
	}
	k := &fakeKernel{}
	if err := f.Run(context.Background(), k); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(k.calls) != 1 || k.calls[0] != "print(1)" {
		t.Fatalf("calls = %q, want [print(1)]", k.calls)
	}
	if !strings.Contains(out.String(), "Python 3 (Google Colab Runtime)") {
		t.Errorf("stdout = %q, want banner", out.String())
	}
	if !strings.Contains(out.String(), "Goodbye!") {
		t.Errorf("stdout = %q, want goodbye", out.String())
	}
}

func TestTTYQuitAliases(t *testing.T) {
	t.Setenv("COLAB_TEST_TTY", "0")
	t.Setenv("COLAB_TEST_STDIN_TTY", "0")
	for _, cmd := range []string{"/quit", "quit()", "exit()"} {
		var out, errOut bytes.Buffer
		f, err := NewTTY(strings.NewReader(cmd+"\nprint(1)\n"), &out, &errOut)
		if err != nil {
			t.Fatalf("NewTTY: %v", err)
		}
		k := &fakeKernel{}
		if err := f.Run(context.Background(), k); err != nil {
			t.Fatalf("Run(%q): %v", cmd, err)
		}
		if len(k.calls) != 0 {
			t.Errorf("quit alias %q executed %q, want none", cmd, k.calls)
		}
	}
}

func TestTTYMiscInputs(t *testing.T) {
	t.Setenv("COLAB_TEST_TTY", "0")
	t.Setenv("COLAB_TEST_STDIN_TTY", "0")
	var out, errOut bytes.Buffer
	f, _ := NewTTY(strings.NewReader("\n   \nexit()\n"), &out, &errOut)
	k := &fakeKernel{}
	if err := f.Run(context.Background(), k); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(k.calls) != 0 {
		t.Errorf("calls = %q, want none for blank input", k.calls)
	}
}

func TestEditorEnterSubmits(t *testing.T) {
	// Upstream ::test_repl_key_bindings: "enter" validates/handles the buffer.
	e := &lineEditor{r: bytes.NewReader([]byte("print(1)\r")), raw: true}
	evs := drainEvents(e.Events(context.Background()))
	if len(evs) < 1 || evs[0].kind != eventSubmit || evs[0].code != "print(1)" {
		t.Fatalf("events = %+v, want submit print(1)", evs)
	}
}

func TestEditorCtrlJAndAltEnterInsertNewline(t *testing.T) {
	// Upstream ::test_repl_key_bindings: "c-j" and "escape enter" insert "\n".
	for _, in := range []string{
		"for i in range(2):\n    print(i)\r", // Ctrl-J
		"x = 1\x1b\rY = 2\r",                 // Alt-Enter
	} {
		e := &lineEditor{r: bytes.NewReader([]byte(in)), raw: true}
		evs := drainEvents(e.Events(context.Background()))
		if len(evs) < 1 || evs[0].kind != eventSubmit {
			t.Fatalf("input %q: events = %+v, want submit", in, evs)
		}
		if !strings.Contains(evs[0].code, "\n") {
			t.Errorf("input %q: code = %q, want embedded newline", in, evs[0].code)
		}
	}
}

func TestEditorCtrlCInterrupts(t *testing.T) {
	// Upstream ::test_repl_run_exceptions: KeyboardInterrupt prints newline.
	e := &lineEditor{r: bytes.NewReader([]byte("abc\x03")), raw: true}
	evs := drainEvents(e.Events(context.Background()))
	var sawInterrupt bool
	for _, ev := range evs {
		if ev.kind == eventInterrupt {
			sawInterrupt = true
		}
		if ev.kind == eventSubmit {
			t.Fatalf("unexpected submit %q after Ctrl-C", ev.code)
		}
	}
	if !sawInterrupt {
		t.Fatalf("events = %+v, want interrupt", evs)
	}
}

func TestEditorHistoryUpDown(t *testing.T) {
	t.Setenv("COLAB_TEST_TTY", "0")
	e := &lineEditor{
		r:       bytes.NewReader([]byte("\x1b[A\r")),
		raw:     true,
		history: []string{"previous()"},
	}
	evs := drainEvents(e.Events(context.Background()))
	if len(evs) < 1 || evs[0].kind != eventSubmit || evs[0].code != "previous()" {
		t.Fatalf("events = %+v, want recalled previous()", evs)
	}
}

func TestTTYRestoresConsoleOnExit(t *testing.T) {
	t.Setenv("COLAB_TEST_TTY", "0")
	t.Setenv("COLAB_TEST_STDIN_TTY", "0")
	f, err := NewTTY(strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("NewTTY: %v", err)
	}
	tf := f.(*ttyFrontend)
	restored := 0
	tf.onRestore = func() { restored++ }
	tf.rawFD, tf.orig = 99999, &term.State{} // closed fd: Restore fails harmlessly
	if err := f.Run(context.Background(), &fakeKernel{}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if restored != 1 {
		t.Fatalf("restore called %d times, want 1", restored)
	}
}

func TestTTYCtrlCCancelsExecution(t *testing.T) {
	t.Setenv("COLAB_TEST_TTY", "0")
	t.Setenv("COLAB_TEST_STDIN_TTY", "0")
	var out, errOut bytes.Buffer
	f, err := NewTTY(bytes.NewReader([]byte("x\r\x03")), &out, &errOut)
	if err != nil {
		t.Fatalf("NewTTY: %v", err)
	}
	tf := f.(*ttyFrontend)
	tf.rawEnabled = true // synthetic raw input; no real TTY involved
	k := &fakeKernel{fn: func(ctx context.Context, code string, opts ExecOptions) (Result, error) {
		<-ctx.Done()
		return Result{}, ctx.Err()
	}}
	if err := f.Run(context.Background(), k); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(errOut.String(), "Execution failed:") {
		t.Errorf("stderr = %q, want execution failure diagnostic", errOut.String())
	}
}

func TestEditorUTF8Input(t *testing.T) {
	e := &lineEditor{r: bytes.NewReader([]byte("你好\r")), raw: true}
	evs := drainEvents(e.Events(context.Background()))
	if len(evs) < 1 || evs[0].kind != eventSubmit || evs[0].code != "你好" {
		t.Fatalf("events = %+v, want submit 你好", evs)
	}
}

func TestVisibleRunesIgnoresANSI(t *testing.T) {
	if got := visibleRunes("\x1b[38;5;196mred\x1b[0m"); got != 3 {
		t.Fatalf("visibleRunes = %d, want 3", got)
	}
}

func TestVisibleRunesCountsCJKWidth(t *testing.T) {
	// East-Asian wide runes occupy two terminal columns. The previous rune
	// count under-counted them and drifted the cursor.
	if got := visibleRunes("你好"); got != 4 {
		t.Fatalf("visibleRunes(你好) = %d, want 4", got)
	}
}

func TestRedrawLeavesCursorAtEndOfLastLine(t *testing.T) {
	var out bytes.Buffer
	f := &ttyFrontend{baseFrontend: baseFrontend{out: &out}}
	redraw := f.makeRedraw(false)
	redraw("first\nsecond")
	got := out.String()
	if !strings.Contains(got, "\r\x1b[J"+ttyPrompt+"first\nsecond") {
		t.Fatalf("redraw = %q", got)
	}
	// A shrinking buffer must move the cursor back up before clearing.
	out.Reset()
	redraw("x")
	if !strings.Contains(out.String(), "\x1b[1A") {
		t.Fatalf("shrink redraw = %q, want cursor-up", out.String())
	}
}

func TestHighlightPython(t *testing.T) {
	got := HighlightPython("def f():\n    return True\n")
	if !strings.Contains(got, "\x1b[") {
		t.Fatalf("HighlightPython = %q, want ANSI colour codes", got)
	}
	if !strings.Contains(got, "return") {
		t.Fatalf("HighlightPython = %q, want token text", got)
	}
}

// F-06 regression: application-mode Down (ESC O B) must tail-reset exactly
// like CSI Down (ESC [ B): past the newest entry the buffer clears.
func TestEditorApplicationDownResetsToTail(t *testing.T) {
	e := &lineEditor{
		r:       bytes.NewReader([]byte("\x1b[A\x1bOB\r")),
		raw:     true,
		history: []string{"one", "two"},
		histIdx: 2,
	}
	evs := drainEvents(e.Events(context.Background()))
	if len(evs) < 1 || evs[0].kind != eventSubmit {
		t.Fatalf("events = %+v, want submit", evs)
	}
	if evs[0].code != "" {
		t.Fatalf("submit code = %q; want empty after ESC O B tail-reset", evs[0].code)
	}
	if e.histIdx != len(e.history) {
		t.Fatalf("histIdx = %d; want %d (tail)", e.histIdx, len(e.history))
	}
}

// F-06 regression: multi-line history entries must round-trip through the
// persisted file instead of flattening into separate single lines.
func TestREPLHistoryRoundTripsMultiLine(t *testing.T) {
	t.Setenv("COLAB_CONFIG_DIR", t.TempDir())
	entries := []string{"a\nb", "single()", "x\ty\"z\\w", "é"}
	saveREPLHistory(entries)
	got := loadREPLHistory()
	if len(got) != len(entries) {
		t.Fatalf("loaded %d entries %q; want %d %q", len(got), got, len(entries), entries)
	}
	for i := range entries {
		if got[i] != entries[i] {
			t.Fatalf("entry %d = %q; want %q (all: %q)", i, got[i], entries[i], got)
		}
	}
}

// Legacy plain-line history files must still load entry-per-line.
func TestREPLHistoryLoadsLegacyPlainLines(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COLAB_CONFIG_DIR", dir)
	histDir := filepath.Join(dir, "history")
	if err := os.MkdirAll(histDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(histDir, "repl_history"), []byte("one()\ntwo()\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := loadREPLHistory()
	if len(got) != 2 || got[0] != "one()" || got[1] != "two()" {
		t.Fatalf("legacy load = %q; want [one() two()]", got)
	}
}

// F-06 regression: after a multi-line submit, the first redraw of the next
// prompt must not move the cursor up over the previous output. prevLines is
// reset when the editor clears its buffer on Enter.
// lockedBuffer is a mutex-guarded bytes.Buffer: the editor goroutine writes
// redraws while the test goroutine polls, so unsynchronised access races
// under -race (CI). The mutex makes the polling reads explicit and safe.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *lockedBuffer) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Len()
}

func (l *lockedBuffer) tailFrom(mark int) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.b.String()
	if mark > len(s) {
		return ""
	}
	return s[mark:]
}

func TestEditorRedrawAfterSubmitDoesNotEraseOutput(t *testing.T) {
	out := &lockedBuffer{}
	f := &ttyFrontend{baseFrontend: baseFrontend{out: out}}
	pipeR, pipeW := io.Pipe()
	defer func() { _ = pipeW.Close(); _ = pipeR.Close() }()
	// reset wired exactly as ttyFrontend.Run wires it.
	e := &lineEditor{r: pipeR, raw: true, redraw: f.makeRedraw(false), reset: f.resetPrevLines}
	events := e.Events(context.Background())

	// Type a two-line buffer: "a", Ctrl-J, "b" — redraw track 2 lines.
	if _, err := io.WriteString(pipeW, "a\nb"); err != nil {
		t.Fatal(err)
	}
	// Enter submits and clears the buffer.
	if _, err := io.WriteString(pipeW, "\r"); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-events:
		if ev.kind != eventSubmit || ev.code != "a\nb" {
			t.Fatalf("events: %+v; want submit a\\nb", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no submit event")
	}
	mark := out.Len()

	// First keystroke of the next prompt: redraw must not cursor-up.
	if _, err := io.WriteString(pipeW, "x"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(out.tailFrom(mark), "x") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	tail := out.tailFrom(mark)
	if strings.Contains(tail, "\x1b[1A") {
		t.Fatalf("redraw after submit erased prior output lines: %q (full %q)", tail, out.String())
	}
	_ = pipeW.Close()
	for range events {
	}
}

// P3-3 regression: the per-submit cancel func must be invoked when the
// execution goroutine reports completion, while Run is still alive (so the
// deferred signal-context stop cannot mask a dropped cancel). Before the
// fix execCancel was set to nil without being called and the execution
// context stayed live until Run returned.
func TestTTYExecCancelInvokedOnCompletion(t *testing.T) {
	t.Setenv("COLAB_TEST_TTY", "0")
	t.Setenv("COLAB_TEST_STDIN_TTY", "0")
	t.Setenv("COLAB_CONFIG_DIR", t.TempDir())
	pipeR, pipeW := io.Pipe()
	defer func() { _ = pipeW.Close(); _ = pipeR.Close() }()
	out := &lockedBuffer{}
	var errOut lockedBuffer
	f, err := NewTTY(pipeR, out, &errOut)
	if err != nil {
		t.Fatalf("NewTTY: %v", err)
	}
	tf := f.(*ttyFrontend)
	tf.rawEnabled = true // synthetic raw input; no real TTY involved
	ctxCh := make(chan context.Context, 1)
	k := &fakeKernel{fn: func(ctx context.Context, _ string, _ ExecOptions) (Result, error) {
		ctxCh <- ctx
		return Result{}, nil
	}}
	runErr := make(chan error, 1)
	go func() { runErr <- f.Run(context.Background(), k) }()
	if _, err := io.WriteString(pipeW, "x\r"); err != nil {
		t.Fatal(err)
	}
	var execCtx context.Context
	select {
	case execCtx = <-ctxCh:
	case <-time.After(3 * time.Second):
		t.Fatal("kernel Execute was never called")
	}
	deadline := time.Now().Add(3 * time.Second)
	for execCtx.Err() == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if execCtx.Err() == nil {
		t.Fatal("per-execution cancel was never invoked after completion")
	}
	_ = pipeW.Close()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after EOF")
	}
}

// P3-3 regression: on parent-context cancellation with an execution
// running, Run must cancel and join the execution goroutine (bounded)
// before returning, not return while it may still render. Before the fix
// Run returned immediately, so the first select below fired at once.
func TestTTYRunWaitsForExecutionAfterContextCancel(t *testing.T) {
	t.Setenv("COLAB_TEST_TTY", "0")
	t.Setenv("COLAB_TEST_STDIN_TTY", "0")
	t.Setenv("COLAB_CONFIG_DIR", t.TempDir())
	pipeR, pipeW := io.Pipe()
	defer func() { _ = pipeW.Close(); _ = pipeR.Close() }()
	out := &lockedBuffer{}
	var errOut lockedBuffer
	f, err := NewTTY(pipeR, out, &errOut)
	if err != nil {
		t.Fatalf("NewTTY: %v", err)
	}
	tf := f.(*ttyFrontend)
	tf.rawEnabled = true // synthetic raw input; no real TTY involved
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	k := &fakeKernel{fn: func(_ context.Context, _ string, _ ExecOptions) (Result, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release // ignore ctx: the goroutine is still running after cancel
		return Result{}, nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runErr := make(chan error, 1)
	go func() { runErr <- f.Run(ctx, k) }()
	if _, err := io.WriteString(pipeW, "x\r"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("kernel Execute was never entered")
	}
	cancel()
	select {
	case err := <-runErr:
		t.Fatalf("Run returned (%v) while execution goroutine still running", err)
	case <-time.After(250 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-runErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run error = %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after execution finished")
	}
}

// P3-8 regression: an execution that ignores its cancelled ctx past
// execJoinTimeout is abandoned — Run returns (bounded) and logs the
// abandonment to errOut instead of silently dropping the goroutine.
func TestTTYRunLogsAndAbandonsExecutionAfterJoinTimeout(t *testing.T) {
	t.Setenv("COLAB_TEST_TTY", "0")
	t.Setenv("COLAB_TEST_STDIN_TTY", "0")
	t.Setenv("COLAB_CONFIG_DIR", t.TempDir())

	oldTimeout := execJoinTimeout
	execJoinTimeout = 50 * time.Millisecond
	t.Cleanup(func() { execJoinTimeout = oldTimeout })

	pipeR, pipeW := io.Pipe()
	defer func() { _ = pipeW.Close(); _ = pipeR.Close() }()
	out := &lockedBuffer{}
	var errOut lockedBuffer
	f, err := NewTTY(pipeR, out, &errOut)
	if err != nil {
		t.Fatalf("NewTTY: %v", err)
	}
	tf := f.(*ttyFrontend)
	tf.rawEnabled = true // synthetic raw input; no real TTY involved
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	k := &fakeKernel{fn: func(_ context.Context, _ string, _ ExecOptions) (Result, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release // ignore ctx entirely: forces the abandon path
		return Result{}, nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runErr := make(chan error, 1)
	go func() { runErr <- f.Run(ctx, k) }()
	if _, err := io.WriteString(pipeW, "x\r"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("kernel Execute was never entered")
	}
	cancel()
	select {
	case err := <-runErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run error = %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after execJoinTimeout; want bounded abandonment")
	}
	if !strings.Contains(errOut.String(), "abandoning it") {
		t.Fatalf("stderr = %q, want an abandonment log line", errOut.String())
	}
	// Let the abandoned goroutine finish (buffered execDone send) so no
	// goroutine outlives the suite.
	released = true
	close(release)
	time.Sleep(100 * time.Millisecond)
}
