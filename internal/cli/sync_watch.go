package cli

// TIER 3 ADDITION (sync --watch). A polling loop over the EXISTING sync engine
// (runSync via sync's RunE). No fsnotify dependency, no daemon: the loop is
// context-cancellable and iteration-bounded, and exits when done.

import (
	"context"
	"time"
)

// syncWatch runs step at most max times, waiting interval between iterations.
// It is a pure helper so cancellation and bounding are directly testable, and
// shares its loop with watchLoop (CLI-07).
func syncWatch(ctx context.Context, interval time.Duration, max int, step func() error) error {
	if interval <= 0 {
		interval = time.Second
	}
	if max <= 0 {
		max = 1
	}
	return pollLoop(ctx, interval, max, false, func(context.Context) error { return step() })
}
