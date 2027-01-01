package cost

import (
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// BE-47: SetClock and SetMaxBytes mutate fields that Append reads under the
// ledger mutex. They must take the same mutex; run with -race.
func TestLedgerSettersAreSafeAgainstConcurrentAppend(t *testing.T) {
	l := New(filepath.Join(t.TempDir(), "ccu.jsonl"))
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if err := l.Append(Sample{Source: "usage", Balance: 1}); err != nil {
					t.Errorf("Append: %v", err)
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 200; j++ {
			l.SetClock(func() time.Time { return time.Unix(int64(j), 0) })
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 200; j++ {
			l.SetMaxBytes(int64(512 + j))
		}
	}()
	wg.Wait()
	if l.maxBytes != int64(512+199) {
		t.Fatalf("maxBytes = %d; SetMaxBytes lost an update", l.maxBytes)
	}
}
