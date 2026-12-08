package mcpserver_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/20Youssef10/golab/internal/mcpserver"
	"github.com/20Youssef10/golab/internal/nb"
)

func writeNBFile(t *testing.T) string {
	t.Helper()
	n := nb.NewNotebook()
	a := nb.NewCodeCell("# @title Load\nprint('a')")
	a.ID = "cell-a"
	b := nb.NewCodeCell("print('b')\n")
	b.ID = "cell-b"
	n.Cells = []nb.Cell{a, b}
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

func readNBFile(t *testing.T, p string) *nb.Notebook {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	n, err := nb.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// C12: nb list/read are read-only local tools; edit/insert are confirm-gated.
func TestNBToolsListReadEditInsert(t *testing.T) {
	bin, _, _ := fakeGolabBin(t)
	_, cs := newTestServer(t, bin)
	path := writeNBFile(t)

	list := call(t, cs, "colab_nb_list_cells", map[string]any{"path": path})
	if list.IsError {
		t.Fatalf("list: %q", textOf(t, list))
	}
	if m := resultMap(t, list); m["cell_count"] != float64(2) {
		t.Fatalf("list result: %v", m)
	}

	read := call(t, cs, "colab_nb_read_cell", map[string]any{"path": path, "cell": "cell-b"})
	if read.IsError {
		t.Fatalf("read: %q", textOf(t, read))
	}
	cells, _ := resultMap(t, read)["cells"].([]any)
	if len(cells) != 1 {
		t.Fatalf("read cells: %v", resultMap(t, read))
	}
	cell0, _ := cells[0].(map[string]any)
	if !strings.Contains(cell0["source"].(string), "print('b')") {
		t.Fatalf("read cell: %v", cell0)
	}

	// Edit without confirm: error, file unchanged.
	denied := call(t, cs, "colab_nb_edit_cell", map[string]any{"path": path, "cell": "cell-b", "source": "print('changed')"})
	if !denied.IsError || !strings.Contains(textOf(t, denied), "confirm: true") {
		t.Fatalf("edit gate: %q", textOf(t, denied))
	}
	if got := readNBFile(t, path); string(got.Cells[1].Source) != "print('b')\n" {
		t.Fatalf("gated edit mutated file: %q", got.Cells[1].Source)
	}

	edited := call(t, cs, "colab_nb_edit_cell", map[string]any{"path": path, "cell": "cell-b", "source": "print('changed')", "confirm": true})
	if edited.IsError {
		t.Fatalf("edit: %q", textOf(t, edited))
	}
	if got := readNBFile(t, path); string(got.Cells[1].Source) != "print('changed')" {
		t.Fatalf("edited source = %q", got.Cells[1].Source)
	}

	deniedInsert := call(t, cs, "colab_nb_insert_cell", map[string]any{"path": path, "source": "print('c')"})
	if !deniedInsert.IsError {
		t.Fatal("insert ran without confirm")
	}
	inserted := call(t, cs, "colab_nb_insert_cell", map[string]any{"path": path, "source": "print('c')", "confirm": true})
	if inserted.IsError {
		t.Fatalf("insert: %q", textOf(t, inserted))
	}
	got := readNBFile(t, path)
	if len(got.Cells) != 3 || string(got.Cells[2].Source) != "print('c')" || got.Cells[2].ID == "" {
		t.Fatalf("after insert: %+v", got.Cells)
	}
}

// C12: colab_exec accepts an optional cell selector forwarded as --cell=.
func TestExecToolCellSelectorForwarded(t *testing.T) {
	bin, log, _ := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_LOG", log)
	_, cs := newTestServer(t, bin)
	res := call(t, cs, "colab_exec", map[string]any{
		"session": "vm", "code": "", "file": "/tmp/cells.ipynb", "cell": "cell-b", "confirm": true,
	})
	if res.IsError {
		t.Fatalf("exec: %q", textOf(t, res))
	}
	argv, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(argv), "--cell=cell-b") {
		t.Fatalf("argv lacks --cell: %q", argv)
	}
}

// C13 (client level): a progressToken meta field produces
// notifications/progress delivered to the client's handler.
func TestClientProgressNotification(t *testing.T) {
	bin, _, _ := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_MODE", "ndjson")
	srv, err := mcpserver.NewServer(mcpserver.Config{GolabBin: bin})
	if err != nil {
		t.Fatal(err)
	}
	t1, t2 := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(context.Background(), t1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	msgs := make(chan string, 16)
	client := mcp.NewClient(&mcp.Implementation{Name: "progress-client", Version: "1.0.0"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			select {
			case msgs <- req.Params.Message:
			default:
			}
		},
	})
	cs, err := client.Connect(context.Background(), t2, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "colab_sessions", Meta: mcp.Meta{"progressToken": "tok-1"},
	})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if res.IsError {
		t.Fatalf("call error: %q", textOf(t, res))
	}
	select {
	case m := <-msgs:
		if !strings.Contains(m, "one") {
			t.Fatalf("first progress = %q", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no progress notification received")
	}
}

// C13: prompts and resource templates are listed and readable.
func TestPromptsAndResourceTemplates(t *testing.T) {
	bin, _, _ := fakeGolabBin(t)
	t.Setenv("FAKE_GOLAB_MODE", "okndjson")
	_, cs := newTestServer(t, bin)

	prompts, err := cs.ListPrompts(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListPrompts: %v", err)
	}
	names := map[string]bool{}
	for _, p := range prompts.Prompts {
		names[p.Name] = true
	}
	for _, want := range []string{"colab_debug_cuda_oom", "colab_safe_gpu_experiment", "colab_security_audit"} {
		if !names[want] {
			t.Errorf("missing prompt %s (have %v)", want, names)
		}
	}
	got, err := cs.GetPrompt(context.Background(), &mcp.GetPromptParams{Name: "colab_debug_cuda_oom", Arguments: map[string]string{"session": "s1"}})
	if err != nil {
		t.Fatalf("GetPrompt: %v", err)
	}
	if len(got.Messages) == 0 {
		t.Fatal("empty prompt messages")
	}

	templates, err := cs.ListResourceTemplates(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListResourceTemplates: %v", err)
	}
	uris := map[string]bool{}
	for _, rt := range templates.ResourceTemplates {
		uris[rt.URITemplate] = true
	}
	for _, want := range []string{"golab://session/{name}/status", "golab://jobs/{id}/log"} {
		if !uris[want] {
			t.Errorf("missing template %s (have %v)", want, uris)
		}
	}
	read, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "golab://session/s1/status"})
	if err != nil {
		t.Fatalf("ReadResource template: %v", err)
	}
	if len(read.Contents) == 0 || !strings.Contains(read.Contents[0].Text, "ok from fake") {
		t.Fatalf("template contents: %+v", read.Contents)
	}
}
