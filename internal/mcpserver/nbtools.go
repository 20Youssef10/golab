package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/20Youssef10/golab/internal/nb"
	"github.com/20Youssef10/golab/internal/platform"
)

// Cell-level notebook tools (C12): local .ipynb manipulation via
// internal/nb, no subprocess and no VM. List/read are read-only; edit and
// insert write the local file atomically and are confirm-gated. Selectors
// share exec --cell semantics (0-based index, cell id, or # @title);
// read/edit additionally accept exactly-one resolution per their contract
// documented on each input.

// nbPathLocks serialises load→modify→save cycles per notebook path so two
// concurrent edit/insert calls on the same file cannot lose an update.
// Entries are refcounted: refs (guarded by the registry mutex) counts
// current holders plus waiters, and the unlock closure returned by
// lockNotebookPath removes the entry when the last user unlocks. The map
// is therefore bounded by concurrently locked paths, not by every path
// ever seen in the process. The registry variable itself is a deliberate
// process-lifetime exception named in AGENTS.md; its entries are not.
type nbPathLockEntry struct {
	mu   sync.Mutex
	refs int // guarded by nbPathLocks.Mutex
}

var nbPathLocks = struct {
	sync.Mutex
	m map[string]*nbPathLockEntry
}{m: map[string]*nbPathLockEntry{}}

func lockNotebookPath(p string) func() {
	key := p
	if abs, err := filepath.Abs(p); err == nil {
		key = abs
	}
	nbPathLocks.Lock()
	entry, ok := nbPathLocks.m[key]
	if !ok {
		entry = &nbPathLockEntry{}
		nbPathLocks.m[key] = entry
	}
	entry.refs++
	nbPathLocks.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		nbPathLocks.Lock()
		entry.refs--
		if entry.refs == 0 {
			// Still the registered entry: refs>0 prevented any
			// earlier removal, and new callers increment under
			// the registry mutex before they can join.
			delete(nbPathLocks.m, key)
		}
		nbPathLocks.Unlock()
	}
}

type nbListInput struct {
	Path string `json:"path" jsonschema:"Local .ipynb notebook path on this host"`
}

type nbCellView struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	CellType string `json:"cell_type"`
	Title    string `json:"title,omitempty"`
	Source   string `json:"source,omitempty"`
	Preview  string `json:"preview,omitempty"`
}

type nbListOutput struct {
	Path      string       `json:"path"`
	CellCount int          `json:"cell_count"`
	Cells     []nbCellView `json:"cells"`
}

type nbReadInput struct {
	Path string `json:"path" jsonschema:"Local .ipynb notebook path on this host"`
	Cell string `json:"cell" jsonschema:"Cell selector: 0-based index, cell id, or # @title label; all matching cells are returned"`
}

type nbReadOutput struct {
	Path  string       `json:"path"`
	Cells []nbCellView `json:"cells"`
}

type nbEditInput struct {
	Path    string `json:"path" jsonschema:"Local .ipynb notebook path on this host"`
	Cell    string `json:"cell" jsonschema:"Cell selector resolving to exactly one cell: 0-based index, cell id, or unique # @title label"`
	Source  string `json:"source" jsonschema:"Replacement cell source (full source, not a patch)"`
	Confirm bool   `json:"confirm,omitempty" jsonschema:"Required: editing writes the local notebook file"`
}

func (in nbEditInput) isConfirmed() bool { return in.Confirm }

type nbEditOutput struct {
	Path     string `json:"path"`
	Index    int    `json:"index"`
	ID       string `json:"id"`
	CellType string `json:"cell_type"`
}

type nbInsertInput struct {
	Path     string  `json:"path" jsonschema:"Local .ipynb notebook path on this host"`
	Source   string  `json:"source" jsonschema:"Source of the new cell"`
	CellType *string `json:"cell_type,omitempty" jsonschema:"New cell type: code (default) or markdown"`
	Index    *int    `json:"index,omitempty" jsonschema:"0-based insertion index into all cells; omit to append at the end"`
	Confirm  bool    `json:"confirm,omitempty" jsonschema:"Required: inserting writes the local notebook file"`
}

func (in nbInsertInput) isConfirmed() bool { return in.Confirm }

type nbInsertOutput struct {
	Path      string `json:"path"`
	Index     int    `json:"index"`
	ID        string `json:"id"`
	CellCount int    `json:"cell_count"`
}

func registerNBTools(s *mcp.Server) {
	registerDirect(s, &mcp.Tool{
		Name:        "colab_nb_list_cells",
		Description: "Read-only: list cells (index, id, type, title, preview) of a local .ipynb notebook. No file is written and no VM is involved.",
		Annotations: readOnly("List notebook cells"),
	}, nil, func(_ context.Context, in nbListInput) (nbListOutput, error) {
		n, err := loadNotebook(in.Path)
		if err != nil {
			return nbListOutput{}, err
		}
		out := nbListOutput{Path: in.Path, CellCount: len(n.Cells), Cells: make([]nbCellView, 0, len(n.Cells))}
		for i := range n.Cells {
			out.Cells = append(out.Cells, cellView(&n.Cells[i], i, false))
		}
		return out, nil
	})

	registerDirect(s, &mcp.Tool{
		Name:        "colab_nb_read_cell",
		Description: "Read-only: read the full source of cell(s) selected by 0-based index, cell id, or # @title label in a local .ipynb notebook. No file is written.",
		Annotations: readOnly("Read a notebook cell"),
	}, nil, func(_ context.Context, in nbReadInput) (nbReadOutput, error) {
		n, err := loadNotebook(in.Path)
		if err != nil {
			return nbReadOutput{}, err
		}
		idxs, err := resolveReadSelector(n, in.Cell)
		if err != nil {
			return nbReadOutput{}, err
		}
		out := nbReadOutput{Path: in.Path, Cells: make([]nbCellView, 0, len(idxs))}
		for _, i := range idxs {
			out.Cells = append(out.Cells, cellView(&n.Cells[i], i, true))
		}
		return out, nil
	})

	registerDirect(s, &mcp.Tool{
		Name:        "colab_nb_edit_cell",
		Description: "MUTATING (local only): replace the source of exactly one cell (by 0-based index, cell id, or unique # @title label) in a local .ipynb notebook and write it back atomically. Requires confirm:true because a local file is written; no VM is allocated.",
		Annotations: mutating("Edit a notebook cell"),
	}, func(in nbEditInput) error { return requireConfirm("colab_nb_edit_cell", in) },
		func(_ context.Context, in nbEditInput) (nbEditOutput, error) {
			unlock := lockNotebookPath(in.Path)
			defer unlock()
			n, err := loadNotebook(in.Path)
			if err != nil {
				return nbEditOutput{}, err
			}
			idx, err := nb.ResolveCellForEdit(n, in.Cell)
			if err != nil {
				return nbEditOutput{}, err
			}
			cell := &n.Cells[idx]
			cell.Source = nb.MultilineString(in.Source)
			if cell.CellType == "code" {
				// Stale outputs no longer describe the new source.
				cell.Outputs = nil
				cell.ExecutionCount = nil
			}
			if err := saveNotebook(in.Path, n); err != nil {
				return nbEditOutput{}, err
			}
			return nbEditOutput{Path: in.Path, Index: idx, ID: cell.ID, CellType: cell.CellType}, nil
		})

	registerDirect(s, &mcp.Tool{
		Name:        "colab_nb_insert_cell",
		Description: "MUTATING (local only): insert a new code or markdown cell into a local .ipynb notebook (at a 0-based index, or appended) and write it back atomically. Requires confirm:true because a local file is written; no VM is allocated.",
		Annotations: mutating("Insert a notebook cell"),
	}, func(in nbInsertInput) error { return requireConfirm("colab_nb_insert_cell", in) },
		func(_ context.Context, in nbInsertInput) (nbInsertOutput, error) {
			unlock := lockNotebookPath(in.Path)
			defer unlock()
			n, err := loadNotebook(in.Path)
			if err != nil {
				return nbInsertOutput{}, err
			}
			ct := "code"
			if in.CellType != nil && strings.TrimSpace(*in.CellType) != "" {
				ct = strings.ToLower(strings.TrimSpace(*in.CellType))
			}
			if ct != "code" && ct != "markdown" {
				return nbInsertOutput{}, fmt.Errorf("cell_type must be code or markdown, got %q", ct)
			}
			idx := len(n.Cells)
			if in.Index != nil {
				idx = *in.Index
				if idx < 0 || idx > len(n.Cells) {
					return nbInsertOutput{}, fmt.Errorf("index %d out of range (notebook has %d cells)", idx, len(n.Cells))
				}
			}
			var cell nb.Cell
			if ct == "markdown" {
				cell = nb.NewMarkdownCell(in.Source)
			} else {
				cell = nb.NewCodeCell(in.Source)
			}
			n.Cells = append(n.Cells, nb.Cell{})
			copy(n.Cells[idx+1:], n.Cells[idx:])
			n.Cells[idx] = cell
			if err := saveNotebook(in.Path, n); err != nil {
				return nbInsertOutput{}, err
			}
			return nbInsertOutput{Path: in.Path, Index: idx, ID: cell.ID, CellCount: len(n.Cells)}, nil
		})
}

func loadNotebook(p string) (*nb.Notebook, error) {
	if strings.TrimSpace(p) == "" {
		return nil, errors.New("path is required")
	}
	if !strings.HasSuffix(strings.ToLower(p), ".ipynb") {
		return nil, fmt.Errorf("path %q is not a .ipynb notebook", filepath.Base(p))
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("read notebook: %w", err)
	}
	return nb.Parse(data)
}

func saveNotebook(p string, n *nb.Notebook) error {
	data, err := nb.Marshal(n)
	if err != nil {
		return err
	}
	mode := os.FileMode(0o600)
	if info, err := os.Stat(p); err == nil {
		mode = info.Mode().Perm()
	}
	return platform.WriteFileAtomic(p, data, mode)
}

func cellView(c *nb.Cell, idx int, full bool) nbCellView {
	v := nbCellView{Index: idx, ID: c.ID, CellType: c.CellType}
	if title := nb.Title(string(c.Source)); title != "" {
		v.Title = title
	}
	if full {
		v.Source = string(c.Source)
	} else {
		v.Preview = previewSource(string(c.Source))
	}
	return v
}

func previewSource(src string) string {
	line := src
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	runes := []rune(line)
	if len(runes) > 120 {
		return string(runes[:120]) + "…"
	}
	return line
}

// resolveReadSelector returns every cell (any type) matching the selector:
// an integer index is that one cell; otherwise id/title matches collect.
func resolveReadSelector(n *nb.Notebook, selector string) ([]int, error) {
	sel := strings.TrimSpace(selector)
	if sel == "" {
		return nil, errors.New("cell selector is required")
	}
	if idx, err := strconv.Atoi(sel); err == nil {
		if idx < 0 || idx >= len(n.Cells) {
			return nil, fmt.Errorf("cell index %d out of range (notebook has %d cells)", idx, len(n.Cells))
		}
		return []int{idx}, nil
	}
	var out []int
	for i := range n.Cells {
		c := &n.Cells[i]
		if c.ID == sel || nb.Title(string(c.Source)) == sel {
			out = append(out, i)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no cell matches selector %q (try an index, a cell id, or a # @title label)", sel)
	}
	return out, nil
}
