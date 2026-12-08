package nb

import (
	"reflect"
	"testing"
)

func selectorNotebook() *Notebook {
	n := NewNotebook()
	md := NewMarkdownCell("# Notes")
	md.ID = "md-1"
	a := NewCodeCell("# @title Load data\nx = 1")
	a.ID = "cell-a"
	b := NewCodeCell("print(x)")
	b.ID = "cell-b"
	c := NewCodeCell("# @title Load data\ny = 2")
	c.ID = "cell-c"
	n.Cells = []Cell{md, a, b, c}
	return n
}

// C12: selectors resolve by overall cell index, cell id, or # @title;
// only code cells are executable targets.
func TestResolveCellSelector(t *testing.T) {
	n := selectorNotebook()
	cases := []struct {
		sel  string
		want []int
	}{
		{"1", []int{1}},
		{"cell-b", []int{2}},
	}
	for _, tc := range cases {
		got, err := ResolveCellSelector(n, tc.sel)
		if err != nil {
			t.Fatalf("%q: %v", tc.sel, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			// nil vs empty normalised by caller expectation below
			if !(len(got) == 0 && len(tc.want) == 0) {
				t.Errorf("%q: got %v want %v", tc.sel, got, tc.want)
			}
		}
	}
	for _, bad := range []string{"", "99", "-1", "no-such-cell", "0", "md-1", "Load data"} { // 0/md-1 are the markdown cell; duplicate titles are ambiguous
		if _, err := ResolveCellSelector(n, bad); err == nil {
			t.Errorf("selector %q unexpectedly resolved", bad)
		}
	}
}

// ResolveCellForEdit resolves to exactly one cell of any type.
func TestResolveCellForEdit(t *testing.T) {
	n := selectorNotebook()
	idx, err := ResolveCellForEdit(n, "cell-b")
	if err != nil || idx != 2 {
		t.Fatalf("cell-b: idx=%d err=%v", idx, err)
	}
	idx, err = ResolveCellForEdit(n, "0")
	if err != nil || idx != 0 {
		t.Fatalf("index 0 markdown: idx=%d err=%v", idx, err)
	}
	if _, err := ResolveCellForEdit(n, "Load data"); err == nil {
		t.Fatal("ambiguous title resolved for edit")
	}
}
