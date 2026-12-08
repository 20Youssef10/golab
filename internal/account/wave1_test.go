package account

import (
	"os"
	"path/filepath"
	"testing"
)

// H-07: RemoveLocalState deletes a named account's isolated leftovers
// (session store + .bak/.lock, settings, token file, history/<account>)
// and never touches the default account's legacy files.
func TestWave1RemoveLocalStateCleansNamedAccountOnly(t *testing.T) {
	dir := t.TempDir()
	hist := filepath.Join(dir, "history")
	seed := func(name string) {
		for _, p := range []string{
			filepath.Join(dir, SessionsFileName(name)),
			filepath.Join(dir, SessionsFileName(name)+".bak"),
			filepath.Join(dir, SessionsFileName(name)+".lock"),
			filepath.Join(dir, SettingsFileName(name)),
			filepath.Join(dir, TokenFileName(name)),
			filepath.Join(dir, TokenFileName(name)+".lock"),
		} {
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	seed("alice")
	seed(DefaultName)
	if err := os.MkdirAll(filepath.Join(hist, "alice"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hist, "alice", "vm1.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(hist, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hist, "keep.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := RemoveLocalState(dir, hist, "alice"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(dir, SessionsFileName("alice")),
		filepath.Join(dir, SessionsFileName("alice")+".bak"),
		filepath.Join(dir, SettingsFileName("alice")),
		filepath.Join(dir, TokenFileName("alice")),
		filepath.Join(hist, "alice"),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("leftover %q present (%v)", p, err)
		}
	}
	for _, p := range []string{
		filepath.Join(dir, SessionsFileName(DefaultName)),
		filepath.Join(dir, SettingsFileName(DefaultName)),
		filepath.Join(hist, "keep.jsonl"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("default-account file %q wrongly removed: %v", p, err)
		}
	}
	// Removing the default account is a no-op by contract.
	if err := RemoveLocalState(dir, hist, DefaultName); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, SessionsFileName(DefaultName))); err != nil {
		t.Errorf("default sessions.json removed: %v", err)
	}
}
