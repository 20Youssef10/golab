// Package account manages named profiles and their isolated local state.
//
// A legacy single-user install (one OAuth token plus one sessions.json) is
// adopted on first use as the "default" profile without moving or rewriting
// either file: the legacy keyring entry and fallback token remain the default
// account's token, and sessions.json remains its session store. Named accounts
// get their own token and session files (see names.go). No credential is ever
// included in an error or a log message.
package account

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/gofrs/flock"

	"github.com/20Youssef10/golab/internal/platform"
)

const (
	// DefaultName is the profile adopted from a pre-accounts installation.
	DefaultName = "default"
	// FileName is the versioned profile registry in the config dir.
	FileName = "accounts.json"
	// CurrentVersion is stamped on every registry write.
	CurrentVersion = 1
)

var (
	// ErrCorrupt means the registry exists but cannot be parsed or validated.
	// It is never treated as empty: a corrupt file must abort, not reset.
	ErrCorrupt = errors.New("corrupt accounts registry")
	// ErrNotInitialized means no registry file exists yet.
	ErrNotInitialized = errors.New("accounts registry not initialized")
	// ErrUnsafeFile means the registry path is a symlink, directory or a file
	// with permissions that expose its contents.
	ErrUnsafeFile = errors.New("unsafe accounts registry")
	// ErrNotFound means the named profile does not exist.
	ErrNotFound = errors.New("account not found")
	// ErrExists means a profile with that name already exists.
	ErrExists = errors.New("account already exists")
	// ErrActive means the active profile needs an explicit override to remove.
	ErrActive = errors.New("account is active")
	// ErrLast means the final profile cannot be removed.
	ErrLast = errors.New("cannot remove the last account")
)

// Profile is one named account. Email may be empty until the first successful
// authentication. No token material is ever stored in the registry.
type Profile struct {
	Name      string   `json:"name"`
	Email     string   `json:"email,omitempty"`
	Provider  string   `json:"provider,omitempty"`
	Scopes    []string `json:"scopes,omitempty"`
	CreatedAt string   `json:"created_at"`
}

// File is the on-disk registry shape.
type File struct {
	Version  int       `json:"version"`
	Active   string    `json:"active"`
	Profiles []Profile `json:"profiles"`
}

// Registry is a locked, atomically-written accounts.json.
type Registry struct{ path string }

// Path returns the default registry path in the config dir.
func Path() (string, error) {
	d, err := platform.ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, FileName), nil
}

// New creates the registry directory if needed. An empty path uses Path().
func New(path string) (*Registry, error) {
	if path == "" {
		var err error
		path, err = Path()
		if err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return &Registry{path: path}, nil
}

// Path returns the underlying file path.
func (r *Registry) Path() string { return r.path }

func (r *Registry) locked(fn func() error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	lock := flock.New(r.path + ".lock")
	ok, err := lock.TryLockContext(ctx, 50*time.Millisecond)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("timed out acquiring accounts lock for %s: %w", r.path, err)
		}
		return err
	}
	if !ok {
		return fmt.Errorf("timed out acquiring accounts lock for %s", r.path)
	}
	defer func() { _ = lock.Unlock() }()
	return fn()
}

func defaultFile() File {
	return File{
		Version: CurrentVersion,
		Active:  DefaultName,
		Profiles: []Profile{{
			Name:      DefaultName,
			Provider:  "oauth2",
			CreatedAt: time.Now().UTC().Format(time.RFC3339),
		}},
	}
}

// Ensure loads the registry, adopting a legacy install as the default profile
// when no registry exists. A corrupt or newer-version registry aborts.
func (r *Registry) Ensure() (File, error) {
	var out File
	err := r.locked(func() error {
		f, err := r.loadLocked()
		if errors.Is(err, ErrNotInitialized) {
			out = defaultFile()
			return r.writeLocked(out)
		}
		if err != nil {
			return err
		}
		out = f
		return nil
	})
	return out, err
}

// Load returns the current registry. A missing registry is ErrNotInitialized;
// callers that want migration should use Ensure.
func (r *Registry) Load() (File, error) {
	var out File
	err := r.locked(func() error {
		var err error
		out, err = r.loadLocked()
		return err
	})
	return out, err
}

func (r *Registry) loadLocked() (File, error) {
	// BE-12: shared private-file read (no-follow open, descriptor type check,
	// post-read identity check) instead of a package-local copy.
	b, _, err := platform.ReadPrivateFile(r.path)
	if errors.Is(err, os.ErrNotExist) {
		return File{}, ErrNotInitialized
	}
	if err != nil {
		if errors.Is(err, platform.ErrNotRegular) || errors.Is(err, platform.ErrChangedDuringRead) {
			return File{}, fmt.Errorf("%w: %s", ErrUnsafeFile, r.path)
		}
		if errors.Is(err, syscall.ELOOP) {
			return File{}, fmt.Errorf("%w: %s", ErrUnsafeFile, r.path)
		}
		return File{}, err
	}
	if runtime.GOOS != "windows" {
		if err := platform.MakePrivate(r.path); err != nil {
			return File{}, err
		}
		final, err := os.Lstat(r.path)
		if err != nil {
			return File{}, err
		}
		if final.Mode().Perm()&0o077 != 0 {
			return File{}, fmt.Errorf("%w: %s mode %o", ErrUnsafeFile, r.path, final.Mode().Perm())
		}
	}
	if strings.TrimSpace(string(b)) == "" {
		return File{}, fmt.Errorf("%w: %s is empty", ErrCorrupt, r.path)
	}
	var f File
	if err := json.Unmarshal(b, &f); err != nil {
		return File{}, fmt.Errorf("%w: %s: %w", ErrCorrupt, r.path, err)
	}
	if err := validateFile(f); err != nil {
		return File{}, err
	}
	return f, nil
}

func validateFile(f File) error {
	// Exactly CurrentVersion is accepted. Version 0 is what a file with no
	// "version" member decodes to, and it is not a legacy form: golab has
	// stamped CurrentVersion on every write since the registry was
	// introduced and nothing migrates from 0, so such a file was not
	// written by golab and is corrupt rather than an older schema.
	if f.Version != CurrentVersion {
		return fmt.Errorf("%w: unsupported version %d", ErrCorrupt, f.Version)
	}
	if len(f.Profiles) == 0 {
		return fmt.Errorf("%w: no profiles", ErrCorrupt)
	}
	// Uniqueness is case-folded (P3-5): derived per-account file names
	// differ only by case, so "Alice" and "alice" would be the same files
	// on a case-insensitive volume. The registry guards that collision on
	// every platform, not only where the filesystem would.
	seen := make(map[string]bool, len(f.Profiles))
	for _, p := range f.Profiles {
		if ValidateName(p.Name) != nil {
			return fmt.Errorf("%w: invalid profile name", ErrCorrupt)
		}
		folded := strings.ToLower(p.Name)
		if seen[folded] {
			return fmt.Errorf("%w: duplicate profile %q", ErrCorrupt, p.Name)
		}
		seen[folded] = true
	}
	if !seen[strings.ToLower(f.Active)] {
		return fmt.Errorf("%w: active profile %q does not exist", ErrCorrupt, f.Active)
	}
	return nil
}

// writeLocked publishes a complete registry with temp + fsync + rename.
func (r *Registry) writeLocked(f File) error {
	f.Version = CurrentVersion
	sort.Slice(f.Profiles, func(i, j int) bool { return f.Profiles[i].Name < f.Profiles[j].Name })
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	// Shared atomic write (SEC-07/H-08): temp + fsync + Windows-safe
	// replace without pre-deleting accounts.json (the old delete-then-rename
	// left a crash window with no registry at all) + parent-dir fsync.
	if err := platform.WriteFileAtomic(r.path, b, 0o600); err != nil {
		return err
	}
	return platform.MakePrivate(r.path)
}

// List returns profiles sorted by name.
func (r *Registry) List() ([]Profile, error) {
	f, err := r.Load()
	if err != nil {
		return nil, err
	}
	out := append([]Profile(nil), f.Profiles...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Account names are unique case-insensitively (see Add and validateFile),
// but the two kinds of registry access treat casing differently on purpose:
//
//   - Mutations that only touch the registry (SetActive, Update) accept any
//     casing and always keep the stored spelling; they never rename an entry.
//   - Get and Remove are exact-match. Callers derive per-account storage
//     (sessions/settings/token files, keyring user, history directory) from
//     the lookup string rather than from Profile.Name, so a case-insensitive
//     Get would resolve "alice" to an empty parallel store for a profile
//     stored as "Alice", and a case-insensitive Remove would delete the
//     registry entry while leaving that store and its keyring token behind.
//
// A name that differs from a stored profile only by case fails closed as
// ErrNotFound, and notFoundError names the stored spelling so the user can
// correct it. notFoundError wraps ErrNotFound, so callers that test
// errors.Is(err, ErrNotFound) are unaffected.

// notFoundError reports name as missing. When a stored profile differs from
// name only by case, the error also names that profile's spelling.
func notFoundError(f File, name string) error {
	for _, p := range f.Profiles {
		if strings.EqualFold(p.Name, name) {
			return fmt.Errorf("%w: %s (spell the name as stored; did you mean %q?)", ErrNotFound, name, p.Name)
		}
	}
	return fmt.Errorf("%w: %s", ErrNotFound, name)
}

// Get returns one profile. The lookup is exact-match; see the package
// comment on casing above notFoundError.
func (r *Registry) Get(name string) (Profile, error) {
	f, err := r.Load()
	if err != nil {
		return Profile{}, err
	}
	// BE-09: names are unique case-insensitively (validateFile), so lookup
	// folds case too; the profile is returned with its STORED spelling so
	// callers derive per-account storage from Profile.Name.
	if i := foldIndex(f, name); i >= 0 {
		return f.Profiles[i], nil
	}
	return Profile{}, notFoundError(f, name)
}

// Active returns the name of the active profile.
func (r *Registry) Active() (string, error) {
	f, err := r.Load()
	if err != nil {
		return "", err
	}
	return f.Active, nil
}

// Add stores a new profile. It does not change the active profile.
func (r *Registry) Add(p Profile) error {
	if err := ValidateName(p.Name); err != nil {
		return err
	}
	if p.CreatedAt == "" {
		p.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	return r.locked(func() error {
		f, err := r.loadLocked()
		if err != nil {
			return err
		}
		for _, existing := range f.Profiles {
			if existing.Name == p.Name {
				return fmt.Errorf("%w: %s", ErrExists, p.Name)
			}
			// Case-folded collision (P3-5): a differently-cased name would
			// derive the same files on case-insensitive volumes.
			if strings.EqualFold(existing.Name, p.Name) {
				return fmt.Errorf("%w: %s conflicts with existing account %q (account names are case-insensitive)", ErrExists, p.Name, existing.Name)
			}
		}
		f.Profiles = append(f.Profiles, p)
		return r.writeLocked(f)
	})
}

// SetActive selects an existing profile. The name may be given in any
// casing; the registry records Active with the stored spelling.
func (r *Registry) SetActive(name string) error {
	return r.locked(func() error {
		f, err := r.loadLocked()
		if err != nil {
			return err
		}
		i := foldIndex(f, name)
		if i < 0 {
			return notFoundError(f, name)
		}
		f.Active = f.Profiles[i].Name
		return r.writeLocked(f)
	})
}

// Update applies fn to an existing profile without losing its other metadata.
// The name may be given in any casing; fn must not change the profile's name.
func (r *Registry) Update(name string, fn func(*Profile)) error {
	return r.locked(func() error {
		f, err := r.loadLocked()
		if err != nil {
			return err
		}
		i := foldIndex(f, name)
		if i < 0 {
			return notFoundError(f, name)
		}
		stored := f.Profiles[i].Name
		fn(&f.Profiles[i])
		if f.Profiles[i].Name != stored {
			return errors.New("account update must not change the profile name")
		}
		return r.writeLocked(f)
	})
}

// foldIndex returns the index of the profile whose name equals name
// case-insensitively, or -1. Names are unique on that comparison, so there
// is at most one match.
func foldIndex(f File, name string) int {
	for i := range f.Profiles {
		if strings.EqualFold(f.Profiles[i].Name, name) {
			return i
		}
	}
	return -1
}

// Remove deletes a profile. The active profile needs force=true; the last
// remaining profile can never be removed. Removing the active profile falls
// back to the first remaining one so active is never dangling.
//
// The lookup folds case like Get (BE-09). Callers that clear the account's
// keyring token and delete its local files MUST use Profile.Name (the stored
// spelling) rather than the string they looked up with; the CLI and the
// composition root canonicalise the name right after Get.
func (r *Registry) Remove(name string, force bool) error {
	return r.locked(func() error {
		f, err := r.loadLocked()
		if err != nil {
			return err
		}
		if len(f.Profiles) <= 1 {
			return ErrLast
		}
		found := foldIndex(f, name)
		if found < 0 {
			return notFoundError(f, name)
		}
		name = f.Profiles[found].Name // canonical spelling from here on
		if f.Active == name && !force {
			return fmt.Errorf("%w: %s", ErrActive, name)
		}
		f.Profiles = append(f.Profiles[:found], f.Profiles[found+1:]...)
		if f.Active == name {
			// Prefer the legacy default profile as the fallback; it is the
			// predictable home for a signed-in single-user install.
			f.Active = f.Profiles[0].Name
			for _, p := range f.Profiles {
				if p.Name == DefaultName {
					f.Active = DefaultName
					break
				}
			}
		}
		return r.writeLocked(f)
	})
}
