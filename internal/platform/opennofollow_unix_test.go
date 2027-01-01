//go:build !windows

package platform

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A symlink at the final element must be refused by the kernel (ELOOP),
// never followed — even when its target is a perfectly regular file.
func TestOpenNoFollowRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.json")
	if err := os.WriteFile(target, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unsupported here: %v", err)
	}
	f, _, err := OpenNoFollow(link)
	if err == nil {
		_ = f.Close()
		t.Fatal("symlink was followed; want refusal")
	}
	if errors.Is(err, ErrNotRegular) {
		t.Fatalf("symlink misreported as %v", err)
	}
	if !errors.Is(err, syscall.ELOOP) {
		t.Logf("note: refusal is %v (not ELOOP); still a refusal", err)
	}
}

// A FIFO must be refused without blocking: the open is non-blocking and the
// type check runs on the descriptor before any read is attempted. The test
// fails (rather than hangs) if the implementation regresses to a blocking
// open, via a bounded wait on the call.
func TestOpenNoFollowRefusesFIFOWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		f, _, err := OpenNoFollow(fifo)
		if f != nil {
			_ = f.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNotRegular) {
			t.Fatalf("FIFO error = %v, want ErrNotRegular", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OpenNoFollow blocked on a FIFO; O_NONBLOCK is missing")
	}
}
