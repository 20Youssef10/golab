package state

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/20Youssef10/golab/internal/logx"
)

// H-08.1: the .bak hard link must be refreshed on every write. Previously
// os.Link ignored EEXIST, so the backup froze at the second write forever.
func TestWave1BakRefreshesOnEveryWrite(t *testing.T) {
	s := newTestStore(t)
	put := func(url string) {
		t.Helper()
		if err := s.Put(Session{Name: "s1", Token: logx.NewSecret("tok"), URL: url, Endpoint: "ep"}); err != nil {
			t.Fatal(err)
		}
	}
	put("https://v1")
	put("https://v2")
	put("https://v3")
	b, err := os.ReadFile(s.Path() + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "https://v2") {
		t.Fatalf(".bak does not reflect the previous write (v2): %s", b)
	}
	if strings.Contains(string(b), "https://v1") {
		t.Fatalf(".bak is stale (still v1): %s", b)
	}
}

// H-08.2: UnmarshalJSON must reject a negative schema_version exactly like
// versionFromRaw does; a corrupt file aborts rather than being accepted.
func TestWave1NegativeSchemaVersionRejected(t *testing.T) {
	s := newTestStore(t)
	body := `{"schema_version": -1, "s1": {"name": "s1", "token": "t", "url": "", "endpoint": "e"}}`
	if err := os.WriteFile(s.Path(), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.List(); err == nil || !strings.Contains(err.Error(), ErrCorrupt.Error()) {
		t.Fatalf("List error = %v; want ErrCorrupt", err)
	}
}

// DRIFT-04: the default update URL must not point at the dead PyPI page for
// the Python CLI; golab self-update uses the GitHub releases API (also the
// value written here so config consumers see the real endpoint).
func TestWave1DefaultSettingsUpdateURLIsGitHub(t *testing.T) {
	u := DefaultSettings().UpdateURL
	if strings.Contains(u, "pypi") {
		t.Fatalf("default UpdateURL still PyPI: %q", u)
	}
	if u != "" && !strings.Contains(u, "github.com/20Youssef10/golab") && !strings.Contains(u, "api.github.com/repos/20Youssef10/golab") {
		t.Fatalf("default UpdateURL = %q; want GitHub releases endpoint for this repo (or empty)", u)
	}
}

// 2026-12-09-remaining (update_url bug): a persisted settings.json written
// by the Python CLI (shared config dir) still carries its PyPI update_url.
// loadLocked must migrate the known legacy value(s) — https, http and
// trailing-slash variants, scheme/host case-insensitively — to the golab
// default in memory, persist the migration on the next Update, and leave
// custom URLs (including other PyPI-looking paths) untouched. A missing
// file still yields the defaults unchanged.
func TestWave1LegacyPyPIUpdateURLMigratedOnLoad(t *testing.T) {
	loadWithURL := func(t *testing.T, updateURL string) Settings {
		t.Helper()
		path := filepath.Join(t.TempDir(), "settings.json")
		body := fmt.Sprintf(`{"update_url": %q, "enable_update_check": true}`, updateURL)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := newSettingsStoreOn(t, path).Load()
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	for _, legacy := range []string{
		"https://pypi.org/pypi/google-colab-cli/json",
		"http://pypi.org/pypi/google-colab-cli/json",
		"https://pypi.org/pypi/google-colab-cli/json/",
		"HTTPS://PYPI.ORG/pypi/google-colab-cli/json",
	} {
		if got := loadWithURL(t, legacy); got.UpdateURL != DefaultSettings().UpdateURL {
			t.Errorf("legacy %q loaded as %q; want golab default %q", legacy, got.UpdateURL, DefaultSettings().UpdateURL)
		}
	}

	for _, custom := range []string{
		"https://example.com/releases/latest",
		"https://pypi.org/pypi/some-other-package/json",
		"https://github.com/20Youssef10/golab/releases/latest",
	} {
		if got := loadWithURL(t, custom); got.UpdateURL != custom {
			t.Errorf("custom %q loaded as %q; want preserved", custom, got.UpdateURL)
		}
	}

	// The migration persists on load itself (still under the store
	// lock): throttled update checks never write settings back, so an
	// in-memory-only migration would leave the dead PyPI URL on disk
	// indefinitely (user-reported on v1.0.0).
	path := filepath.Join(t.TempDir(), "settings.json")
	body := `{"update_url": "https://pypi.org/pypi/google-colab-cli/json", "enable_update_check": true}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newSettingsStoreOn(t, path)
	if _, err := s.Load(); err != nil {
		t.Fatal(err)
	}
	b0, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b0), DefaultSettings().UpdateURL) || strings.Contains(string(b0), "pypi") {
		t.Fatalf("migration not persisted on Load: %s", b0)
	}
	if err := s.Update(func(st *Settings) { st.DefaultSession = "s1" }); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), DefaultSettings().UpdateURL) || strings.Contains(string(b), "pypi") {
		t.Fatalf("migration not persisted on Update: %s", b)
	}

	// A missing file still yields the defaults unchanged.
	missing := newSettingsStoreOn(t, filepath.Join(t.TempDir(), "settings.json"))
	got, err := missing.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.UpdateURL != DefaultSettings().UpdateURL || !got.EnableUpdateCheck {
		t.Fatalf("missing-file defaults changed: %+v", got)
	}
}
