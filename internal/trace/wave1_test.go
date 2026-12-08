package trace

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
)

// H-09: concurrent Record calls (HTTP transport + WS reader) must never
// interleave bytes within a line, even for lines well over 4 KiB.
func TestWave1ConcurrentRecordsAreWholeLines(t *testing.T) {
	path := t.TempDir() + "/wire.ndjson"
	r, err := New(Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	const n = 24
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			note := fmt.Sprintf("rec-%02d-", i) + strings.Repeat("x", 8192)
			if err := r.Record(Event{Kind: "note", Note: note}); err != nil {
				t.Errorf("Record: %v", err)
			}
		}(i)
	}
	wg.Wait()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != n {
		t.Fatalf("lines = %d, want %d", len(lines), n)
	}
	events, _ := readEvents(t, path)
	if len(events) != n {
		t.Fatalf("parsed events = %d, want %d", len(events), n)
	}
}
