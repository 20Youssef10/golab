package repl

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A4: saveREPLHistory goes through platform.WriteFileAtomic: the history
// file must land owner-only with no temp siblings left behind.
func TestSaveREPLHistoryAtomic(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COLAB_CONFIG_DIR", filepath.Join(dir, "cfg"))
	saveREPLHistory([]string{"print(1)", "x=2\ny=3"})
	path := filepath.Join(dir, "cfg", "history", "repl_history")
	// HistoryDir layout is exercised indirectly: find the file.
	info, err := os.Stat(path)
	if err != nil {
		entries, _ := os.ReadDir(filepath.Join(dir, "cfg"))
		t.Fatalf("history file missing at %s (cfg entries: %v): %v", path, entries, err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("history mode = %o, want 600", info.Mode().Perm())
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") || strings.Contains(e.Name(), ".golab-atomic-") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
	if got := loadREPLHistory(); len(got) != 2 || got[1] != "x=2\ny=3" {
		t.Fatalf("round trip: %q", got)
	}
}
