package state

// B-02 (audit 2026-12-09, WS3 P2-2): a zero-length (or literal `null`)
// EXISTING sessions/settings file must abort with ErrCorrupt, never read as
// an empty store or defaults — the "corrupt file aborts, never resets"
// contract in AGENTS.md. Only a MISSING file means empty/defaults. There is
// no upstream Python equivalent for the empty-file cases (upstream has no
// equivalent truncation guard); the corrupt-abort intent ports
// tests/test_state.py's D-1 regression (see TestCorruptFileAborts).

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/20Youssef10/golab/internal/logx"
)

// emptyOrNullBodies are the existing-file contents that carry no usable
// state value. The `{}` entries are the v1.0.0 pre-release scan item B
// extension: a literal empty object is corruption for sessions/settings
// too (matching the known-hosts store), never an empty store/defaults.
var emptyOrNullBodies = []struct {
	name string
	body string
}{
	{"zero length", ""},
	{"whitespace only", "  \n"},
	{"literal null", "null"},
	{"null with whitespace", " null \n"},
	{"literal empty object", "{}"},
	{"empty object with whitespace", " {} \n"},
}

func TestEmptySessionsFileIsCorrupt(t *testing.T) {
	for _, tc := range emptyOrNullBodies {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t)
			if err := os.WriteFile(s.Path(), []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := s.List(); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("List: expected ErrCorrupt, got %v", err)
			}
			if _, err := s.Get("x"); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("Get: expected ErrCorrupt, got %v", err)
			}
			if err := s.Put(Session{Name: "x"}); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("Put: expected ErrCorrupt, got %v", err)
			}
			if _, err := s.SchemaVersion(); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("SchemaVersion: expected ErrCorrupt, got %v", err)
			}
			if _, err := s.Migrate(false); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("Migrate: expected ErrCorrupt, got %v", err)
			}
		})
	}
}

func TestEmptySettingsFileIsCorrupt(t *testing.T) {
	for _, tc := range emptyOrNullBodies {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "settings.json")
			if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			s, err := NewSettingsStore(p)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Load(); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("Load: expected ErrCorrupt, got %v", err)
			}
		})
	}
}

// A missing file alone still means empty store / defaults (unchanged).
func TestMissingStateFilesKeepEmptyDefaults(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(filepath.Join(dir, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	all, err := s.List()
	if err != nil || len(all) != 0 {
		t.Fatalf("missing sessions List = %v, %v; want empty, nil", all, err)
	}
	if err := s.Put(Session{Name: "x", Token: logx.NewSecret("t")}); err != nil {
		t.Fatalf("Put on missing file: %v", err)
	}

	ss, err := NewSettingsStore(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	v, err := ss.Load()
	if err != nil || !v.EnableUpdateCheck || v.UpdateURL != DefaultSettings().UpdateURL {
		t.Fatalf("missing settings Load = %+v, %v; want defaults", v, err)
	}
}

// B-02 backup destruction: after the main file is truncated to zero bytes a
// failed next write must leave the last good .bak byte-for-byte intact.
// Previously the empty main read as an empty store, so Put succeeded and
// refreshBackup copied the 0-byte file over the good .bak first.
func TestEmptySessionsFileDoesNotClobberBackup(t *testing.T) {
	s := newTestStore(t)
	if err := s.Put(Session{Name: "s1", Token: logx.NewSecret("t"), Endpoint: "ep1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Session{Name: "s2", Token: logx.NewSecret("t"), Endpoint: "ep2"}); err != nil {
		t.Fatal(err)
	}
	bakBefore, err := os.ReadFile(s.Path() + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	// External truncation to zero bytes.
	if err := os.WriteFile(s.Path(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Session{Name: "s3", Token: logx.NewSecret("t")}); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Put after truncation: expected ErrCorrupt, got %v", err)
	}
	bakAfter, err := os.ReadFile(s.Path() + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if string(bakAfter) != string(bakBefore) {
		t.Fatalf(".bak was clobbered by the empty main file:\nbefore: %s\nafter:  %s", bakBefore, bakAfter)
	}
	// The failed write must not have replaced the (empty) main file either.
	if fi, err := os.Stat(s.Path()); err != nil || fi.Size() != 0 {
		t.Fatalf("main file after failed Put: size=%v err=%v; want untouched 0 bytes", fi, err)
	}
}

// Defence in depth at the refreshBackup level itself (also covers the
// SettingsStore.Save path, which writes without reading first): refreshing
// the backup from an empty/null/unreadable file must leave .bak untouched.
func TestRefreshBackupSkipsEmptyOrNullFile(t *testing.T) {
	for _, tc := range emptyOrNullBodies {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, "sessions.json")
			bak := p + ".bak"
			good := []byte("previous good state\n")
			if err := os.WriteFile(bak, good, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			refreshBackup(p, bak)
			got, err := os.ReadFile(bak)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(good) {
				t.Fatalf(".bak = %q, want untouched %q", got, good)
			}
		})
	}
	// Unreadable/missing source also leaves the backup untouched.
	t.Run("missing source", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, "sessions.json")
		bak := p + ".bak"
		good := []byte("previous good state\n")
		if err := os.WriteFile(bak, good, 0o600); err != nil {
			t.Fatal(err)
		}
		refreshBackup(p, bak)
		got, err := os.ReadFile(bak)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(good) {
			t.Fatalf(".bak = %q, want untouched %q", got, good)
		}
	})
}

// Item B counterpart: a literal `{}` main file is corruption too — Put
// must abort with ErrCorrupt and leave the last good .bak (and the main
// file) untouched, exactly like the zero-length case above.
func TestEmptyObjectSessionsFileDoesNotClobberBackup(t *testing.T) {
	s := newTestStore(t)
	if err := s.Put(Session{Name: "s1", Token: logx.NewSecret("t"), Endpoint: "ep1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Session{Name: "s2", Token: logx.NewSecret("t"), Endpoint: "ep2"}); err != nil {
		t.Fatal(err)
	}
	bakBefore, err := os.ReadFile(s.Path() + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Path(), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Session{Name: "s3", Token: logx.NewSecret("t")}); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Put after {} overwrite: expected ErrCorrupt, got %v", err)
	}
	if _, err := s.List(); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("List after {} overwrite: expected ErrCorrupt, got %v", err)
	}
	bakAfter, err := os.ReadFile(s.Path() + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if string(bakAfter) != string(bakBefore) {
		t.Fatalf(".bak was clobbered by the {} main file:\nbefore: %s\nafter:  %s", bakBefore, bakAfter)
	}
	mainAfter, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	if string(mainAfter) != "{}" {
		t.Fatalf("main file after failed Put = %q; want untouched {}", mainAfter)
	}
}

// Settings counterpart: a Save over a truncated settings file must not copy
// the empty file over the last good .bak (Save does not read first, so the
// refreshBackup guard is the only protection on this path).
func TestEmptySettingsFileSaveDoesNotClobberBackup(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	ss, err := NewSettingsStore(p)
	if err != nil {
		t.Fatal(err)
	}
	v, err := ss.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := ss.Save(v); err != nil {
		t.Fatal(err)
	}
	v.LatestVersion = "v2"
	if err := ss.Save(v); err != nil {
		t.Fatal(err)
	}
	bakBefore, err := os.ReadFile(p + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Whether Save refuses or proceeds, the good .bak must survive.
	_ = ss.Save(DefaultSettings())
	bakAfter, err := os.ReadFile(p + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if string(bakAfter) != string(bakBefore) {
		t.Fatalf("settings .bak was clobbered by the empty main file:\nbefore: %s\nafter:  %s", bakBefore, bakAfter)
	}
}
