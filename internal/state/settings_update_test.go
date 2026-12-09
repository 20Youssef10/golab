package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func newSettingsStoreOn(t *testing.T, path string) *SettingsStore {
	t.Helper()
	s, err := NewSettingsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestSettingsUpdateDoesNotLoseSequentialChanges pins P3-1: Update re-reads
// under the lock, so two store instances on the same file (two processes)
// updating different fields sequentially keep both changes. The old
// Load -> mutate -> Save pattern would write the second instance's stale
// snapshot over the first instance's change.
func TestSettingsUpdateDoesNotLoseSequentialChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	a := newSettingsStoreOn(t, path)
	b := newSettingsStoreOn(t, path)

	if err := a.Update(func(s *Settings) { s.DefaultSession = "s1" }); err != nil {
		t.Fatal(err)
	}
	if err := b.Update(func(s *Settings) { s.UsePublicAPI = true }); err != nil {
		t.Fatal(err)
	}
	got, err := a.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.DefaultSession != "s1" || !got.UsePublicAPI {
		t.Fatalf("lost update: %+v", got)
	}
	// A missing file starts from defaults: untouched fields keep them.
	if !got.EnableUpdateCheck || got.UpdateURL == "" {
		t.Fatalf("defaults lost: %+v", got)
	}
}

// TestSettingsUpdateConcurrentStoresKeepAllFields is the contended variant:
// separate store instances updated concurrently, each owning one field,
// must not lose one another's changes because every Update re-reads under
// the flock (P3-1).
func TestSettingsUpdateConcurrentStoresKeepAllFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	seed := newSettingsStoreOn(t, path)
	if _, err := seed.Load(); err != nil {
		t.Fatal(err)
	}

	const workers = 4
	const rounds = 10
	var wg sync.WaitGroup
	errs := make(chan error, workers*rounds)
	for i := 0; i < workers; i++ {
		i := i
		store := newSettingsStoreOn(t, path)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := 0; r < rounds; r++ {
				err := store.Update(func(s *Settings) {
					switch i {
					case 0:
						s.DefaultSession = fmt.Sprintf("s%d", i)
					case 1:
						s.LatestVersion = fmt.Sprintf("v%d", i)
					case 2:
						s.UpdateURL = fmt.Sprintf("https://example.invalid/%d", i)
					case 3:
						s.UsePublicAPI = true
					}
				})
				if err != nil {
					errs <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Update: %v", err)
	}

	got, err := seed.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.DefaultSession != "s0" || got.LatestVersion != "v1" ||
		got.UpdateURL != "https://example.invalid/2" || !got.UsePublicAPI {
		t.Fatalf("lost concurrent update: %+v", got)
	}
}

// TestSettingsUpdateCorruptAndNil pins the failure edges: a corrupt file
// aborts Update with ErrCorrupt and is left byte-for-byte untouched (never
// reset to defaults), and a nil callback is a no-op that writes nothing.
func TestSettingsUpdateCorruptAndNil(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	s := newSettingsStoreOn(t, path)

	if err := s.Update(nil); err != nil {
		t.Fatalf("nil Update: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nil Update wrote a file (stat err = %v)", err)
	}

	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := s.Update(func(st *Settings) { st.DefaultSession = "s1" })
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Update on corrupt file: %v, want ErrCorrupt", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "{not json" {
		t.Fatalf("corrupt file was rewritten: %q", b)
	}
}
