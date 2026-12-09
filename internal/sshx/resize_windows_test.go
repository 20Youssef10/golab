//go:build windows

package sshx

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// E7/P3-9: the Windows polling resizer has no SIGWINCH, so it polls the
// console size (via the getSize seam in terminal.go, here stubbed) every
// 250 ms and forwards only changes. This runs only on Windows CI runners;
// no real console is required because the size source is injected.
func TestWindowsResizeLoopPollsAndForwardsChanges(t *testing.T) {
	var w atomic.Int32
	w.Store(100)
	withRawHooks(t, rawHooks{
		makeRaw: func(int) (*rawState, error) { return &rawState{}, nil },
		restore: func(int, *rawState) error { return nil },
		getSize: func(int) (int, int, error) { return int(w.Load()), 24, nil },
	}, func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		sizes := make(chan windowSize, 4)
		go startResizeWatcher(ctx, 0, sizes)

		// First poll forwards the initial size.
		select {
		case sz := <-sizes:
			if sz.width != 100 || sz.height != 24 {
				t.Fatalf("first resize = %+v; want 100x24", sz)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("polling resizer never forwarded the initial size")
		}

		// An unchanged size is not re-forwarded on later polls.
		select {
		case sz := <-sizes:
			t.Fatalf("unchanged size re-forwarded: %+v", sz)
		case <-time.After(700 * time.Millisecond):
		}

		// A changed size is forwarded on a later poll.
		w.Store(132)
		select {
		case sz := <-sizes:
			if sz.width != 132 || sz.height != 24 {
				t.Fatalf("changed resize = %+v; want 132x24", sz)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("polling resizer never forwarded the changed size")
		}
	})
}
