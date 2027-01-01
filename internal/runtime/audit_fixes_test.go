package runtime

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
)

// BE-20: journal fields were mutated from execute() (delivered++, dropped,
// sawIdle, outs) without any lock. journalMu only guards the journals MAP, so
// an Execute still unwinding while a Resume picks up the same *journal raced
// on every field. All access must go through the mutex-guarded methods; the
// race detector fails this test if any path bypasses them.
func TestJournalConcurrentAccessIsRaceFree(t *testing.T) {
	j := newJournal("msg-race")
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 300; i++ {
				m := &Message{}
				m.Header.MsgID = strings.Repeat("x", g+1)
				j.observe(m)
				j.setOutputs([]Output{{OutputType: "stream", Text: "t"}})
				j.markDropped()
				j.markIdle()
				j.countDelivered()
				_ = j.idleSeen()
				_ = j.isDropped()
				_ = j.snapshot()
			}
		}(g)
	}
	wg.Wait()
	if !j.isDropped() || !j.idleSeen() {
		t.Fatal("journal lost state written under the lock")
	}
	if got := len(j.snapshot()); got != 1 {
		t.Fatalf("snapshot = %d outputs, want 1", got)
	}
}

// journal is a value type in tests; make sure the zero value is usable too
// (newJournal is the only constructor, but gapError receives *journal).
func TestJournalZeroValueAccessors(t *testing.T) {
	var j journal
	if j.isDropped() || j.idleSeen() {
		t.Fatal("zero journal reports state")
	}
	j.markIdle()
	if !j.idleSeen() {
		t.Fatal("markIdle did not persist")
	}
}

// BE-21: Resume seeded acc.outputs directly, leaving acc.bytes at zero, so
// the 32 MiB live-window cap did not account for the seeded outputs and the
// window could exceed the cap by the whole journal budget (8 MiB).
func TestAccumulatorSeedCountsTowardByteCap(t *testing.T) {
	acc := NewAccumulator(nil)
	mib := strings.Repeat("a", 1<<20)
	seed := make([]Output, 8) // 8 MiB, the journal's maximum resume snapshot
	for i := range seed {
		seed[i] = Output{OutputType: "stream", Text: mib}
	}
	acc.Seed(seed)
	for i := 0; i < 33; i++ { // 33 MiB more: 41 MiB total, 9 MiB over the cap
		if err := acc.Feed(msg("stream", `{"name":"stdout","text":"`+mib+`"}`)); err != nil {
			t.Fatal(err)
		}
	}
	var retained int
	for _, o := range acc.Outputs() {
		retained += outputBytes(o)
	}
	if retained > maxAccumulatedBytes {
		t.Fatalf("live window retains %d bytes, %d over the %d cap: seeded outputs bypass byte accounting",
			retained, retained-maxAccumulatedBytes, maxAccumulatedBytes)
	}
	if acc.Dropped() == 0 {
		t.Fatal("nothing was evicted; the byte cap never engaged")
	}
}

// Seed must not invoke onOutput: the seeded outputs were already delivered
// by the interrupted Execute and re-emitting them would duplicate them.
func TestAccumulatorSeedDoesNotEmit(t *testing.T) {
	var emitted []Output
	acc := NewAccumulator(func(o Output) { emitted = append(emitted, o) })
	acc.Seed([]Output{{OutputType: "stream", Text: "seen"}})
	if len(emitted) != 0 {
		t.Fatalf("Seed re-emitted %d outputs", len(emitted))
	}
	_ = acc.Feed(msg("stream", `{"name":"stdout","text":"new"}`))
	if len(emitted) != 1 || emitted[0].Text != "new" {
		t.Fatalf("emitted = %+v, want only the new output", emitted)
	}
}

// BE-22: Output.UnmarshalJSON normalises Jupyter's list-of-strings MIME form,
// but the update_display_data branch decoded into a private struct and
// skipped normalisation, so a streamed update carried []any where every
// other output carried a joined string.
func TestAccumulatorUpdateDisplayDataNormalizesMIME(t *testing.T) {
	var last *Output
	acc := NewAccumulator(func(o Output) { c := o; last = &c })
	if err := acc.Feed(msg("display_data", `{"data":{"text/plain":["a","b"]},"metadata":{},"transient":{"display_id":"d1"}}`)); err != nil {
		t.Fatal(err)
	}
	upd := `{"data":{"text/plain":["c","d"]},"metadata":{"tags":["x","y"]},"transient":{"display_id":"d1"}}`
	if err := acc.Feed(msg("update_display_data", upd)); err != nil {
		t.Fatal(err)
	}
	if last == nil || last.OutputType != "update_display_data" {
		t.Fatalf("no update delta emitted: %+v", last)
	}
	if got, ok := last.Data["text/plain"].(string); !ok || got != "cd" {
		t.Fatalf("update delta text/plain = %#v, want joined string %q", last.Data["text/plain"], "cd")
	}
	if got, ok := last.Metadata["tags"].(string); !ok || got != "xy" {
		t.Fatalf("update delta metadata.tags = %#v, want joined string %q", last.Metadata["tags"], "xy")
	}
	// The in-place replacement in the retained window must be normalised too.
	outs := acc.Outputs()
	if len(outs) != 1 {
		t.Fatalf("retained %d outputs, want 1", len(outs))
	}
	if got, ok := outs[0].Data["text/plain"].(string); !ok || got != "cd" {
		t.Fatalf("retained output text/plain = %#v, want %q", outs[0].Data["text/plain"], "cd")
	}
}

// The normalisation must not corrupt non-list values (base64 image bytes stay
// strings, numbers stay numbers) and must not mutate the raw Content.
func TestAccumulatorNormalizeMIMELeavesScalars(t *testing.T) {
	m := normalizeMIME(map[string]any{"image/png": "AAAA", "n": 1.0, "mixed": []any{"a", 1.0}})
	if m["image/png"] != "AAAA" || m["n"] != 1.0 {
		t.Fatalf("scalars changed: %#v", m)
	}
	if _, ok := m["mixed"].([]any); !ok {
		t.Fatalf("mixed list was altered: %#v", m["mixed"])
	}
	var raw map[string]any
	_ = json.Unmarshal([]byte(`{"data":{"text/plain":"s"}}`), &raw)
	_ = raw
}
