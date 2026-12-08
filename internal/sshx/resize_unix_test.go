//go:build !windows

package sshx

import (
	"bytes"
	"context"
	"os"
	"sync/atomic"
	"syscall"

	"golang.org/x/sys/unix"
	"testing"
	"time"

	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/testutil/fakesshd"
)

// Ports docs/04 §4 / ADR-005: window resize must be forwarded via SIGWINCH on
// Unix. The size source is injected so no real TTY is needed in CI.
func TestResizeViaSIGWINCH(t *testing.T) {
	var w atomic.Int32
	w.Store(100)
	withRawHooks(t, rawHooks{
		makeRaw: func(int) (*rawState, error) { return &rawState{}, nil },
		restore: func(int, *rawState) error { return nil },
		getSize: func(int) (int, int, error) { return int(w.Load()), 24, nil },
	}, func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		sizes := make(chan windowSize, 1)
		go startResizeWatcher(ctx, 0, sizes)

		p, err := os.FindProcess(os.Getpid())
		if err != nil {
			t.Fatal(err)
		}
		w.Store(132)
		// The watcher installs signal.Notify asynchronously. Repeat the signal
		// so the test cannot race with that setup under a loaded CI runner.
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			if err := p.Signal(syscall.SIGWINCH); err != nil {
				t.Skipf("cannot send SIGWINCH: %v", err)
			}
			select {
			case sz := <-sizes:
				if sz.width != 132 || sz.height != 24 {
					t.Fatalf("resize = %+v; want 132x24", sz)
				}
				return
			case <-ticker.C:
			case <-deadline.C:
				t.Fatal("SIGWINCH resize not delivered")
			}
		}
	})
}

// F-05 regression: os.Stdin's fd is 0 on Unix. Resize watching must be gated
// on "stdin is a raw-capable terminal", not on fd != 0. Observed via the
// startResizeWatcherFn seam: the fake server cannot record window-change
// requests sent while it holds a shell (it stops reading requests), so
// watcher startup is the assertable contract here; signal delivery itself is
// covered by TestResizeViaSIGWINCH above.
func TestInteractiveResizeWatchedWhenFdZero(t *testing.T) {
	var w atomic.Int32
	w.Store(100)
	withRawHooks(t, rawHooks{
		makeRaw: func(int) (*rawState, error) { return &rawState{}, nil },
		restore: func(int, *rawState) error { return nil },
		getSize: func(int) (int, int, error) { return int(w.Load()), 24, nil },
	}, func() {
		started := make(chan uintptr, 1)
		oldWatcher := startResizeWatcherFn
		startResizeWatcherFn = func(_ context.Context, fd uintptr, _ chan<- windowSize) {
			select {
			case started <- fd:
			default:
			}
		}
		defer func() { startResizeWatcherFn = oldWatcher }()

		srv := newFakeServer(t, fakesshd.Options{ShellHold: 10 * time.Second})
		// Back fd 0 with a blocking pipe so the session's stdin copy does not
		// hit EOF (real test stdin would end the shell instantly). The
		// original fd 0 is restored afterwards.
		savedStdin, err := unix.Dup(0)
		if err != nil {
			t.Skipf("cannot dup stdin: %v", err)
		}
		pipeR, pipeW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		// unix.Dup2 (Dup3 is Linux-only; plain Dup2 suffices here).
		if err := unix.Dup2(int(pipeR.Fd()), 0); err != nil {
			t.Skipf("cannot dup2 pipe onto fd 0: %v", err)
		}
		// An *os.File wrapping fd 0, exactly like os.Stdin on Unix.
		stdin := os.NewFile(0, "stdin")
		if stdin.Fd() != 0 {
			t.Fatalf("test setup: stdin fd = %d; want 0", stdin.Fd())
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := newRunner(t, Config{
			ProxyURL: srv.URL(), Token: logx.NewSecret("TOK"), Mode: ModeInteractive,
			Identity: writeKey(t), Stdin: stdin, Stdout: &bytes.Buffer{},
			Stderr: &bytes.Buffer{}, StdinTTY: boolPtr(true), StdoutTTY: boolPtr(true),
		})
		done := make(chan struct{})
		go func() {
			_, _ = r.Run(ctx)
			close(done)
		}()
		defer func() {
			cancel()
			<-done
			_ = unix.Dup2(savedStdin, 0)
			_ = pipeR.Close()
			_ = pipeW.Close()
		}()

		select {
		case fd := <-started:
			if fd != 0 {
				t.Fatalf("resize watcher started for fd %d; want 0 (os.Stdin on Unix)", fd)
			}
		case <-done:
			t.Fatal("Run returned before starting resize watcher")
		case <-time.After(5 * time.Second):
			t.Fatal("resize watcher never started for fd 0 session (F-05)")
		}
	})
}
