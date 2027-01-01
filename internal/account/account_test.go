package account

// No upstream Python port: named profiles are a golab extension. These tests
// lock down the migration contract that a legacy single-user install must be
// adopted as account "default" with zero data loss.

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEnsureMigratesLegacySingleUserWithoutDataLoss(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, TokenFileName(DefaultName))
	sessionsPath := filepath.Join(dir, SessionsFileName(DefaultName))
	legacyToken := []byte(`{"refresh_token":"do-not-log-me"}`)
	legacySessions := []byte("{\n  \"schema_version\": 1,\n  \"s1\": {\"name\": \"s1\"}\n}\n")
	if err := os.WriteFile(tokenPath, legacyToken, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sessionsPath, legacySessions, 0o600); err != nil {
		t.Fatal(err)
	}

	r, err := New(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	file, err := r.Ensure()
	if err != nil {
		t.Fatal(err)
	}
	if file.Version != CurrentVersion {
		t.Errorf("version = %d, want %d", file.Version, CurrentVersion)
	}
	if file.Active != DefaultName {
		t.Errorf("active = %q, want %q", file.Active, DefaultName)
	}
	if len(file.Profiles) != 1 || file.Profiles[0].Name != DefaultName {
		t.Fatalf("profiles = %+v, want one %q profile", file.Profiles, DefaultName)
	}
	if file.Profiles[0].CreatedAt == "" {
		t.Error("created_at was not stamped")
	}
	// Migration must not touch the existing token or session bytes.
	gotToken, err := os.ReadFile(tokenPath)
	if err != nil || string(gotToken) != string(legacyToken) {
		t.Errorf("legacy token changed: %q, %v", gotToken, err)
	}
	gotSessions, err := os.ReadFile(sessionsPath)
	if err != nil || string(gotSessions) != string(legacySessions) {
		t.Errorf("legacy sessions changed: %q, %v", gotSessions, err)
	}
	// A second Ensure is a no-op and must not duplicate the default profile.
	again, err := r.Ensure()
	if err != nil || len(again.Profiles) != 1 {
		t.Fatalf("second Ensure = %+v, %v", again, err)
	}
}

func TestEnsureIsIdempotentAfterNamedProfilesExist(t *testing.T) {
	dir := t.TempDir()
	r, err := New(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := r.Add(Profile{Name: "alice", Email: "alice@example.com", Provider: "oauth2"}); err != nil {
		t.Fatal(err)
	}
	if err := r.SetActive("alice"); err != nil {
		t.Fatal(err)
	}
	file, err := r.Ensure()
	if err != nil {
		t.Fatal(err)
	}
	if file.Active != "alice" || len(file.Profiles) != 2 {
		t.Fatalf("Ensure reset named profiles: %+v", file)
	}
}

func TestRegistryRefusesCorruptNewerAndUnsafeFiles(t *testing.T) {
	t.Run("corrupt", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, FileName)
		if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		r, err := New(p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Ensure(); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("corrupt file error = %v, want ErrCorrupt", err)
		}
	})
	t.Run("newer version", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, FileName)
		body := `{"version":99,"active":"default","profiles":[{"name":"default","created_at":"now"}]}`
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		r, err := New(p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Ensure(); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("newer-version error = %v, want ErrCorrupt", err)
		}
	})
	t.Run("dangling active", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, FileName)
		body := `{"version":1,"active":"ghost","profiles":[{"name":"default","created_at":"now"}]}`
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		r, err := New(p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Ensure(); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("dangling active error = %v, want ErrCorrupt", err)
		}
	})
}

func TestRegistryRejectsUnsafeNames(t *testing.T) {
	r, err := New(filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Ensure(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../escape", "a/b", "..", "CON", "bad name", ""} {
		if err := r.Add(Profile{Name: name}); err == nil {
			t.Errorf("Add(%q) was accepted", name)
		}
	}
	profiles, err := r.List()
	if err != nil || len(profiles) != 1 {
		t.Fatalf("unsafe names wrote profiles: %+v, %v", profiles, err)
	}
}

func TestRegistryAddUseAndRemoveRules(t *testing.T) {
	r, err := New(filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := r.Add(Profile{Name: "alice", Email: "alice@example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Add(Profile{Name: "bob"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Add(Profile{Name: "alice"}); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate Add error = %v, want ErrExists", err)
	}
	if err := r.SetActive("ghost"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetActive(ghost) = %v, want ErrNotFound", err)
	}
	if err := r.SetActive("alice"); err != nil {
		t.Fatal(err)
	}
	if active, err := r.Active(); err != nil || active != "alice" {
		t.Fatalf("active = %q, %v", active, err)
	}
	// Active account needs an explicit override.
	if err := r.Remove("alice", false); !errors.Is(err, ErrActive) {
		t.Fatalf("Remove(active,false) = %v, want ErrActive", err)
	}
	if err := r.Remove("alice", true); err != nil {
		t.Fatal(err)
	}
	if err := r.Remove("bob", false); err != nil {
		t.Fatal(err)
	}
	// Never delete the last account.
	if err := r.Remove(DefaultName, true); !errors.Is(err, ErrLast) {
		t.Fatalf("Remove(last) = %v, want ErrLast", err)
	}
	profiles, err := r.List()
	if err != nil || len(profiles) != 1 || profiles[0].Name != DefaultName {
		t.Fatalf("final profiles = %+v, %v", profiles, err)
	}
	if active, err := r.Active(); err != nil || active != DefaultName {
		t.Fatalf("active after remove = %q, %v", active, err)
	}
}

// P3-5: account names are unique case-insensitively, in Add and in the
// on-disk validation, because derived per-account file names differ only
// by case and would collide on case-insensitive volumes. The guard is
// registry-level, so it holds on every platform.
func TestRegistryRejectsCaseFoldedNameCollisions(t *testing.T) {
	r, err := New(filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := r.Add(Profile{Name: "Alice"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alice", "ALICE", "aLiCe"} {
		if err := r.Add(Profile{Name: name}); !errors.Is(err, ErrExists) {
			t.Errorf("Add(%q) colliding with existing Alice: error = %v, want ErrExists", name, err)
		}
	}
	if profiles, err := r.List(); err != nil || len(profiles) != 2 {
		t.Fatalf("collision attempts wrote profiles: %+v, %v", profiles, err)
	}

	// A hand-written registry with fold-colliding profiles is corrupt.
	dir := t.TempDir()
	p := filepath.Join(dir, FileName)
	body := `{"version":1,"active":"Alice","profiles":[{"name":"Alice","created_at":"now"},{"name":"alice","created_at":"now"}]}`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	r2, err := New(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r2.Load(); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("fold-colliding registry error = %v, want ErrCorrupt", err)
	}
}

func TestRegistryUpdateNeverLosesMetadata(t *testing.T) {
	r, err := New(filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Ensure(); err != nil {
		t.Fatal(err)
	}
	created := "2026-01-01T00:00:00Z"
	if err := r.Add(Profile{Name: "alice", Email: "a@example.com", Provider: "oauth2", Scopes: []string{"scope-a"}, CreatedAt: created}); err != nil {
		t.Fatal(err)
	}
	if err := r.Update("alice", func(p *Profile) { p.Email = "new@example.com" }); err != nil {
		t.Fatal(err)
	}
	p, err := r.Get("alice")
	if err != nil {
		t.Fatal(err)
	}
	if p.Email != "new@example.com" || p.Provider != "oauth2" || p.CreatedAt != created || len(p.Scopes) != 1 {
		t.Fatalf("metadata lost on update: %+v", p)
	}
}

func TestPerAccountStorageNamesAreSafeAndIsolated(t *testing.T) {
	if got := KeyringUser(DefaultName); got != "oauth_token" {
		t.Errorf("default keyring user = %q, want the legacy user", got)
	}
	if got := TokenFileName(DefaultName); got != "oauth_token.json" {
		t.Errorf("default token file = %q, want the legacy file", got)
	}
	if got := SessionsFileName(DefaultName); got != "sessions.json" {
		t.Errorf("default sessions file = %q, want the legacy file", got)
	}
	if got := KeyringUser("alice"); got != "oauth_token:alice" {
		t.Errorf("named keyring user = %q", got)
	}
	if got := TokenFileName("alice"); got != "oauth_token_alice.json" {
		t.Errorf("named token file = %q", got)
	}
	if got := SessionsFileName("alice"); got != "sessions_alice.json" {
		t.Errorf("named sessions file = %q", got)
	}
	for _, name := range []string{"../escape", "a/b", "CON", "bad name"} {
		if got := KeyringUser(name); strings.Contains(got, "/") || strings.Contains(got, "..") {
			t.Errorf("unsafe name %q produced keyring user %q", name, got)
		}
	}
}

func TestRegistryWriteIsPrivateAndAtomic(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, FileName)
	r, err := New(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Ensure(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("registry is not a regular file: %v", info.Mode())
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		t.Errorf("registry mode = %o, want owner-only", info.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".golab-tmp-") {
			t.Errorf("temp file was left behind: %s", e.Name())
		}
	}
}

// BE-09: account names are unique case-insensitively (Add and validateFile),
// so the registry mutations that only touch the registry accept any casing
// and always keep the stored spelling — they never rename an entry.
func TestRegistryMutationsAcceptFoldedCaseAndKeepStoredCasing(t *testing.T) {
	r, err := New(filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := r.Add(Profile{Name: "Alice", Email: "a@example.com", Provider: "oauth2"}); err != nil {
		t.Fatal(err)
	}

	// SetActive via a differently-cased name activates the stored profile
	// and records Active with the stored spelling.
	if err := r.SetActive("alice"); err != nil {
		t.Fatalf("SetActive(alice) = %v, want nil for stored %q", err, "Alice")
	}
	if active, err := r.Active(); err != nil || active != "Alice" {
		t.Fatalf("active = %q, %v; want the stored spelling %q", active, err, "Alice")
	}

	// Update via a differently-cased name edits the stored record in place.
	if err := r.Update("aLiCe", func(p *Profile) { p.Email = "new@example.com" }); err != nil {
		t.Fatalf("Update(aLiCe) = %v, want nil for stored %q", err, "Alice")
	}
	profiles, err := r.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 2 {
		t.Fatalf("folded-case mutations changed the profile count: %+v", profiles)
	}
	var alice Profile
	for _, p := range profiles {
		if strings.EqualFold(p.Name, "alice") {
			alice = p
		}
	}
	if alice.Name != "Alice" || alice.Email != "new@example.com" || alice.Provider != "oauth2" {
		t.Fatalf("stored profile = %+v; want name %q kept with the updated email", alice, "Alice")
	}

	// Update still refuses to rename, whichever casing the caller used.
	if err := r.Update("ALICE", func(p *Profile) { p.Name = "Bob" }); err == nil {
		t.Fatal("Update renamed the profile")
	}
	if p, err := r.Get("Alice"); err != nil || p.Name != "Alice" || p.Email != "new@example.com" {
		t.Fatalf("refused rename still changed the profile: %+v, %v", p, err)
	}
}

// BE-09: Get and Remove stay exact-match on purpose. Callers derive
// per-account storage (sessions/settings/token files, keyring user, history
// directory) from the lookup string rather than from Profile.Name, so a
// case-insensitive Get would resolve "alice" to an empty parallel store for
// the profile stored as "Alice", and a case-insensitive Remove would delete
// the registry entry while leaving that store and its keyring token behind.
func TestRegistryGetAndRemoveFoldCase(t *testing.T) {
	r, err := New(filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Ensure(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Alice", "bob"} {
		if err := r.Add(Profile{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.SetActive("bob"); err != nil {
		t.Fatal(err)
	}

	// BE-09: lookup folds case and returns the profile with its STORED
	// spelling, so callers that derive per-account storage from Profile.Name
	// address the right files.
	for _, name := range []string{"alice", "ALICE"} {
		p, err := r.Get(name)
		if err != nil {
			t.Fatalf("Get(%q) error = %v", name, err)
		}
		if p.Name != "Alice" {
			t.Fatalf("Get(%q).Name = %q, want the stored spelling %q", name, p.Name, "Alice")
		}
	}
	// A name with no case-folded counterpart is still not found.
	if _, err := r.Get("carol"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get(carol) error = %v; want ErrNotFound", err)
	}

	if err := r.Remove("alice", true); err != nil {
		t.Fatalf("Remove(alice) error = %v", err)
	}
	profiles, err := r.List()
	if err != nil || len(profiles) != 2 {
		t.Fatalf("profiles after removal = %+v, %v", profiles, err)
	}
	for _, p := range profiles {
		if p.Name == "Alice" {
			t.Fatalf("folded Remove did not delete the stored profile: %+v", profiles)
		}
	}
}

// BE-10: version 0 is not a legacy form. Every registry golab has ever
// written stamps CurrentVersion and nothing migrates from 0, so a file with
// no version (which decodes as 0) is corrupt rather than an older schema.
func TestRegistryRejectsMissingVersion(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, FileName)
	body := `{"active":"default","profiles":[{"name":"default","created_at":"now"}]}`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := New(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Load(); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("versionless registry error = %v, want ErrCorrupt", err)
	}
	// A file that was read must not have been rewritten or reset.
	got, err := os.ReadFile(p)
	if err != nil || string(got) != body {
		t.Fatalf("versionless registry was modified: %q, %v", got, err)
	}
}
