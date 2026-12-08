package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/20Youssef10/golab/internal/nb"
	"github.com/20Youssef10/golab/internal/testutil/fakekernel"
)

func writeCellNotebook(t *testing.T) string {
	t.Helper()
	n := nb.NewNotebook()
	md := nb.NewMarkdownCell("# Notes")
	md.ID = "md-1"
	a := nb.NewCodeCell("# @title Load\nprint('a')")
	a.ID = "cell-a"
	b := nb.NewCodeCell("print('b')")
	b.ID = "cell-b"
	n.Cells = []nb.Cell{md, a, b}
	raw, err := nb.Marshal(n)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "cells.ipynb")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// C12: exec --cell=<id> runs only the selected cell, not prior cells.
func TestExecCellByIDRunsOnlySelected(t *testing.T) {
	h := newHarness(t)
	h.putSession(t, "s1")
	h.kernel.Script(fakekernel.Status("idle"), fakekernel.Reply("ok", nil)) // attach prelude
	h.kernel.Script(fakekernel.Stream("stdout", "b\n"), fakekernel.Status("idle"), fakekernel.Reply("ok", nil))
	path := writeCellNotebook(t)
	if code := h.run(t, "", "exec", "-s", "s1", "-f", path, "--cell", "cell-b"); code != 0 {
		t.Fatalf("exit=%d stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
	}
	execs := h.kernel.Executions()
	if len(execs) != 2 {
		t.Fatalf("executions=%d want 2 (attach + selected cell): %v", len(execs), execs)
	}
	if !strings.Contains(execs[1].Code, "print('b')") || strings.Contains(execs[1].Code, "print('a')") {
		t.Fatalf("selected cell code wrong: %q", execs[1].Code)
	}
}

// C12: exec --cell by # @title and by overall index.
func TestExecCellByTitleAndIndex(t *testing.T) {
	for _, sel := range []string{"Load", "1"} {
		h := newHarness(t)
		h.putSession(t, "s1")
		h.kernel.Script(fakekernel.Status("idle"), fakekernel.Reply("ok", nil))
		h.kernel.Script(fakekernel.Stream("stdout", "a\n"), fakekernel.Status("idle"), fakekernel.Reply("ok", nil))
		path := writeCellNotebook(t)
		if code := h.run(t, "", "exec", "-s", "s1", "-f", path, "--cell", sel); code != 0 {
			t.Fatalf("sel=%q exit=%d stderr=%q", sel, code, h.stderr.String())
		}
		execs := h.kernel.Executions()
		if len(execs) != 2 || !strings.Contains(execs[1].Code, "print('a')") {
			t.Fatalf("sel=%q executions=%d", sel, len(execs))
		}
	}
}

// P1.1: --json records for a selected cell carry the NOTEBOOK cell index,
// not the position in the filtered execution list.
func TestExecCellJSONReportsNotebookIndex(t *testing.T) {
	h := newHarness(t)
	h.putSession(t, "s1")
	h.kernel.Script(fakekernel.Status("idle"), fakekernel.Reply("ok", nil)) // attach prelude
	h.kernel.Script(fakekernel.Stream("stdout", "b\n"), fakekernel.Status("idle"), fakekernel.Reply("ok", nil))
	path := writeCellNotebook(t)
	if code := h.run(t, "", "exec", "-s", "s1", "-f", path, "--cell", "cell-b", "--json"); code != 0 {
		t.Fatalf("exit=%d stderr=%q stdout=%q", code, h.stderr.String(), h.stdout.String())
	}
	records := jsonRecords(t, h.stdout.String())
	if len(records) != 1 {
		t.Fatalf("records = %d: %q", len(records), h.stdout.String())
	}
	// cell-b is notebook index 2 (markdown cell counts), execution position 0.
	if records[0]["cell_index"] != float64(2) {
		t.Fatalf("cell_index = %v, want notebook index 2 (record %v)", records[0]["cell_index"], records[0])
	}
}

// C12: unknown selector (and --cell on a non-notebook) fail before any
// kernel execution / allocation work.
func TestExecCellUnknownFailsBeforeAttach(t *testing.T) {
	h := newHarness(t)
	h.putSession(t, "s1")
	path := writeCellNotebook(t)
	if code := h.run(t, "", "exec", "-s", "s1", "-f", path, "--cell", "nope"); code == 0 {
		t.Fatal("unknown selector accepted")
	}
	if len(h.kernel.Executions()) != 0 {
		t.Fatalf("kernel executions=%d, want 0", len(h.kernel.Executions()))
	}
	py := filepath.Join(t.TempDir(), "x.py")
	if err := os.WriteFile(py, []byte("print(1)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := h.run(t, "", "exec", "-s", "s1", "-f", py, "--cell", "0"); code == 0 {
		t.Fatal("--cell on .py accepted")
	}
	if len(h.kernel.Executions()) != 0 {
		t.Fatalf("kernel executions after .py --cell=%d, want 0", len(h.kernel.Executions()))
	}
}
