package state

import (
	"os"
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
