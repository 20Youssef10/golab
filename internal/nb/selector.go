package nb

import (
	"fmt"
	"strconv"
	"strings"
)

// Cell selector semantics shared by `golab exec --cell`, the MCP
// colab_exec `cell` option and the colab_nb_* tools:
//
//   - a decimal integer is the 0-based index into Notebook.Cells
//     (all cell types counted, matching nbformat order);
//   - otherwise the selector matches a cell ID exactly, or a
//     "# @title …" label exactly.
//
// ResolveCellSelector returns the index of exactly one CODE cell (the
// executable target). A selector that matches only non-code cells, matches
// nothing, matches several code cells (e.g. duplicate "# @title" labels),
// or is out of range is an error: silently running nothing — or several
// billable cells for one selector — would hide a typo behind an allocation.
// Deliberate multi-select is expressed by repeating --cell on the CLI.
func ResolveCellSelector(n *Notebook, selector string) ([]int, error) {
	if n == nil {
		return nil, fmt.Errorf("nb: nil notebook")
	}
	sel := strings.TrimSpace(selector)
	if sel == "" {
		return nil, fmt.Errorf("nb: empty cell selector")
	}
	if idx, err := strconv.Atoi(sel); err == nil {
		if idx < 0 || idx >= len(n.Cells) {
			return nil, fmt.Errorf("nb: cell index %d out of range (notebook has %d cells)", idx, len(n.Cells))
		}
		if n.Cells[idx].CellType != "code" {
			return nil, fmt.Errorf("nb: cell %d is a %s cell, not code", idx, n.Cells[idx].CellType)
		}
		return []int{idx}, nil
	}
	var out []int
	matchedNonCode := false
	for i := range n.Cells {
		c := &n.Cells[i]
		if c.ID == sel || Title(string(c.Source)) == sel {
			if c.CellType == "code" {
				out = append(out, i)
			} else {
				matchedNonCode = true
			}
		}
	}
	if len(out) == 0 {
		if matchedNonCode {
			return nil, fmt.Errorf("nb: selector %q matches only non-code cells", sel)
		}
		return nil, fmt.Errorf("nb: no cell matches selector %q (try an index, a cell id, or a # @title label)", sel)
	}
	if len(out) > 1 {
		return nil, fmt.Errorf("nb: selector %q matches %d code cells; address one by index or cell id (repeat --cell to run several deliberately)", sel, len(out))
	}
	return out, nil
}

// ResolveCellForEdit resolves a selector to exactly one cell of any type
// (editing a markdown cell is legitimate). Ambiguous title matches are an
// error rather than a silent first-match edit.
func ResolveCellForEdit(n *Notebook, selector string) (int, error) {
	if n == nil {
		return -1, fmt.Errorf("nb: nil notebook")
	}
	sel := strings.TrimSpace(selector)
	if sel == "" {
		return -1, fmt.Errorf("nb: empty cell selector")
	}
	if idx, err := strconv.Atoi(sel); err == nil {
		if idx < 0 || idx >= len(n.Cells) {
			return -1, fmt.Errorf("nb: cell index %d out of range (notebook has %d cells)", idx, len(n.Cells))
		}
		return idx, nil
	}
	var matches []int
	for i := range n.Cells {
		c := &n.Cells[i]
		if c.ID == sel || Title(string(c.Source)) == sel {
			matches = append(matches, i)
		}
	}
	switch len(matches) {
	case 0:
		return -1, fmt.Errorf("nb: no cell matches selector %q (try an index, a cell id, or a # @title label)", sel)
	case 1:
		return matches[0], nil
	default:
		return -1, fmt.Errorf("nb: selector %q matches %d cells; address one by index or cell id", sel, len(matches))
	}
}
