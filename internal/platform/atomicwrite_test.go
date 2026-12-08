package platform

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"
)

// The shared atomic-write helper must replace an existing destination on
// every platform (POSIX rename, Windows MoveFileEx REPLACE_EXISTING) without
// a pre-delete window, and must leave no temp files behind.
func TestWriteFileAtomicOverwritesExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(path, []byte("new-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "new-content" {
		t.Fatalf("content = %q, %v", b, err)
	}
	if goruntime.GOOS != "windows" {
		fi, err := os.Stat(path)
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v, %v", fi.Mode(), err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("leftovers = %v, %v", entries, err)
	}
	// A second overwrite must also succeed (the Windows-replace path).
	if err := WriteFileAtomic(path, []byte("third"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "third" {
		t.Fatalf("second overwrite content = %q", b)
	}
}

func TestReplaceAtomicOverwritesExisting(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "download.bin")
	tmp := filepath.Join(dir, ".golab-tmp-1")
	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("streamed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ReplaceAtomic(tmp, target); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "streamed" {
		t.Fatalf("content = %q", b)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatalf("tmp still present: %v", err)
	}
}
