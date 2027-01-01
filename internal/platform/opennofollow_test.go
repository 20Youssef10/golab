package platform

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// OpenNoFollow must open a regular file and return the descriptor's own
// Stat, and refuse a directory — on every platform.
func TestOpenNoFollowRegularFileAndDirectory(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "token.json")
	if err := os.WriteFile(target, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	f, info, err := OpenNoFollow(target)
	if err != nil {
		t.Fatalf("regular file: %v", err)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		t.Fatalf("info mode = %v, want regular", info.Mode())
	}
	buf := make([]byte, 6)
	if _, err := f.Read(buf); err != nil {
		_ = f.Close()
		t.Fatalf("read: %v", err)
	}
	_ = f.Close()
	if string(buf) != "secret" {
		t.Fatalf("read %q", buf)
	}

	if _, _, err := OpenNoFollow(dir); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("directory error = %v, want ErrNotRegular", err)
	}
}
