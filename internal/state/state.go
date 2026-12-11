// Package state persists sessions and settings with the Python CLI's on-disk
// schema, but with cross-process locking, atomic writes and loud failure on a
// corrupt file (fixes defects D-1 and D-2 in docs/01 §10).
package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/namecheck"
	"github.com/20Youssef10/golab/internal/platform"
)

var (
	// ErrCorrupt means the state file exists but cannot be parsed. It must
	// never be treated as an empty store.
	ErrCorrupt = errors.New("corrupt state file")
	// ErrUnsafeFile means the state path is not a regular, owner-only file
	// (e.g. a symbolic link or a directory). It must be refused, never read.
	ErrUnsafeFile = errors.New("unsafe state file")
	// ErrNotFound means the requested session does not exist.
	ErrNotFound = errors.New("session not found")
)

// LastExecution mirrors the Python `last_execution` tuple.
type LastExecution struct {
	Kind  string  `json:"kind"`
	Value *string `json:"value,omitempty"`
	At    string  `json:"at"`
}

// PendingExecution records an execution that may still be running after a
// transport interruption. It is written before Execute and cleared on a
// terminal success, using the same atomic session store as every other field.
// Recovery is necessarily partial: output emitted while the socket was down
// cannot be replayed by this client.
type PendingExecution struct {
	MsgID      string    `json:"msg_id"`
	SessionID  string    `json:"session_id"`
	Delivered  int       `json:"delivered"`
	StartedAt  time.Time `json:"started_at"`
	CodeSHA256 string    `json:"code_sha256"`
}

// Session is the JSON schema of one entry in sessions.json.
type Session struct {
	Name     string      `json:"name"`
	Token    logx.Secret `json:"token"`
	URL      string      `json:"url"`
	Endpoint string      `json:"endpoint"`
	// RuntimeName is the Public API resource name ("runtimes/r-…"). It is
	// optional so legacy sessions.json files (which only have Endpoint) still
	// deserialize, and is omitted from the file when empty.
	RuntimeName    string            `json:"runtime_name,omitempty"`
	TokenExpiresAt *time.Time        `json:"token_expires_at,omitempty"`
	Variant        string            `json:"variant,omitempty"`
	Accelerator    string            `json:"accelerator,omitempty"`
	MachineShape   string            `json:"machine_shape,omitempty"`
	KernelID       string            `json:"kernel_id,omitempty"`
	SessionID      string            `json:"session_id,omitempty"`
	LastExecution  *LastExecution    `json:"last_execution,omitempty"`
	Running        *string           `json:"running,omitempty"`
	Pending        *PendingExecution `json:"pending,omitempty"`

	// Tier 1 item 2: optional local session lifetime and its expiry action.
	// Additive and omitempty so legacy sessions.json files stay valid.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	TTLAction string     `json:"ttl_action,omitempty"`
	// TTLPrunePending marks a session whose TTL stop was attempted but whose
	// local record could not yet be removed (remote unassign or local delete
	// failed). While set, the record must be kept so the possibly-live VM
	// stays tracked and the prune is retried; omitempty keeps legacy files
	// (and the common false case) byte-identical.
	TTLPrunePending bool `json:"ttl_prune_pending,omitempty"`
	// CreatedAt is when this local record was created (additive,
	// omitempty: legacy files without it load as zero/nil).
	CreatedAt *time.Time `json:"created_at,omitempty"`
}

// Settings is the JSON schema of settings.json.
type Settings struct {
	UpdateURL          string     `json:"update_url,omitempty"`
	LastCheck          *time.Time `json:"last_check,omitempty"`
	EnableUpdateCheck  bool       `json:"enable_update_check"`
	LatestVersion      string     `json:"latest_version,omitempty"`
	UsePublicAPI       bool       `json:"use_public_api,omitempty"`
	PublicAPISupported *bool      `json:"public_api_supported,omitempty"`
	TunnelAPISupported *bool      `json:"tunnel_api_supported,omitempty"`
	// DefaultSession is the session selected by `golab use NAME` [tier5].
	// Empty means fall back to GOLAB_SESSION and then the unique-session rule.
	DefaultSession string `json:"default_session,omitempty"`
}

// DefaultSettings returns golab's defaults. UpdateURL points at the
// GitHub releases API actually queried by internal/update/check.go
// (api.github.com/repos/<owner>/<repo>/releases/latest); the Python CLI's
// PyPI URL it replaced is dead for this binary. The field stays in the
// schema for JSON compatibility: a settings file still carrying the old
// PyPI value (shared config dir, written by the Python CLI) is migrated to
// this default in memory at load time (see loadLocked), and `config unset
// update_url` restores this default. The pinned updater never fetches this
// URL directly — owner/repo are pinned in code — it is the human-facing
// default shown by `config`.
func DefaultSettings() Settings {
	return Settings{
		UpdateURL:         "https://api.github.com/repos/20Youssef10/golab/releases/latest",
		EnableUpdateCheck: true,
	}
}

// Store is a locked, atomically-written sessions.json.
type Store struct{ path string }

// NewStore creates the store directory if needed.
func NewStore(path string) (*Store, error) {
	if path == "" {
		var err error
		path, err = platform.SessionsPath()
		if err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return &Store{path: path}, nil
}

// Path returns the underlying file path.
func (s *Store) Path() string { return s.path }

func (s *Store) locked(ctx context.Context, fn func() error) error {
	lock := flock.New(s.path + ".lock")
	ok, err := lock.TryLockContext(ctx, 50*time.Millisecond)
	if err != nil {
		// TryLockContext reports an expired context as (false, ctx.Err()),
		// so the !ok branch below is otherwise unreachable and the caller
		// would see a bare "context deadline exceeded" with no indication
		// of which lock timed out. Wrap it with the lock's identity while
		// keeping DeadlineExceeded matchable via errors.Is.
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("timed out acquiring state lock for %s: %w", s.path, err)
		}
		return err
	}
	if !ok {
		return fmt.Errorf("timed out acquiring state lock for %s", s.path)
	}
	defer func() { _ = lock.Unlock() }()
	return fn()
}

// List returns all sessions, or an empty map if the file does not exist yet.
func (s *Store) List() (map[string]Session, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var out map[string]Session
	err := s.locked(ctx, func() error {
		var err error
		out, err = readSessions(s.path)
		return err
	})
	return out, err
}

// Get returns one session or ErrNotFound.
func (s *Store) Get(name string) (*Session, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var out *Session
	err := s.locked(ctx, func() error {
		sessions, err := readSessions(s.path)
		if err != nil {
			return err
		}
		v, ok := sessions[name]
		if !ok {
			return ErrNotFound
		}
		out = &v
		return nil
	})
	return out, err
}

// MatchAssignment reports whether a locally stored session corresponds to a
// server assignment. The tunnel API identifies an assignment by Endpoint
// ("m-s-…"); the Public API uses the resource name ("runtimes/r-…"). Either
// identity is sufficient (docs/public_api_migration_plan.md §4).
func MatchAssignment(sess Session, endpoint, runtimeName string) bool {
	return (endpoint != "" && sess.Endpoint == endpoint) ||
		(runtimeName != "" && sess.RuntimeName == runtimeName)
}

// Put inserts or replaces a session.
func (s *Store) Put(v Session) error {
	if err := ValidateName(v.Name); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.locked(ctx, func() error {
		sessions, err := readSessions(s.path)
		if err != nil {
			return err
		}
		sessions[v.Name] = v
		// tier6 hunk: stamp the additive schema version on every write.
		return writeJSON(s.path, sessionFile{SchemaVersion: CurrentSchemaVersion, Sessions: sessions})
	})
}

// Delete removes a session. Deleting a missing session is a no-op.
func (s *Store) Delete(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.locked(ctx, func() error {
		sessions, err := readSessions(s.path)
		if err != nil {
			return err
		}
		if _, ok := sessions[name]; !ok {
			return nil
		}
		delete(sessions, name)
		// tier6 hunk: preserve the version stamp across deletes.
		return writeJSON(s.path, sessionFile{SchemaVersion: CurrentSchemaVersion, Sessions: sessions})
	})
}

// SettingsStore is the locked, atomically-written settings.json.
type SettingsStore struct{ path string }

// NewSettingsStore creates the store.
func NewSettingsStore(path string) (*SettingsStore, error) {
	if path == "" {
		var err error
		path, err = platform.SettingsPath()
		if err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return &SettingsStore{path: path}, nil
}

func (s *SettingsStore) locked(ctx context.Context, fn func() error) error {
	lock := flock.New(s.path + ".lock")
	ok, err := lock.TryLockContext(ctx, 50*time.Millisecond)
	if err != nil {
		// As in Store.locked: wrap an expired context so the timeout
		// names this lock, while keeping DeadlineExceeded matchable.
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("timed out acquiring settings lock for %s: %w", s.path, err)
		}
		return err
	}
	if !ok {
		return fmt.Errorf("timed out acquiring settings lock for %s", s.path)
	}
	defer func() { _ = lock.Unlock() }()
	return fn()
}

// Path returns the underlying settings.json path [tier5].
func (s *SettingsStore) Path() string { return s.path }

// Load returns settings, or defaults when the file does not exist.
func (s *SettingsStore) Load() (Settings, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var out Settings
	err := s.locked(ctx, func() error {
		var err error
		out, err = s.loadLocked()
		return err
	})
	return out, err
}

// loadLocked reads settings assuming the caller already holds the store
// lock (see Load and Update). A missing file yields DefaultSettings; an
// existing but empty, null or unparseable file is ErrCorrupt (B-02).
func (s *SettingsStore) loadLocked() (Settings, error) {
	var out Settings
	fi, err := statStateFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return DefaultSettings(), nil
	}
	if err != nil {
		return out, err
	}
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return DefaultSettings(), nil
	}
	if err != nil {
		return out, err
	}
	if err := checkStateFileUnchanged(s.path, fi); err != nil {
		return out, err
	}
	if isEmptyOrNullState(b) {
		// B-02: an existing but empty/null file is corrupt, never
		// defaults. Only a missing file (handled above) means defaults.
		return out, fmt.Errorf("%w: %s: empty, null or {} settings file", ErrCorrupt, s.path)
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return out, fmt.Errorf("%w: %s: %w", ErrCorrupt, s.path, err)
	}
	if isLegacyPyPIUpdateURL(out.UpdateURL) {
		// Legacy migration (2026-12-09-remaining record): the config dir is
		// shared with the Python CLI, whose settings.json carries its PyPI
		// update_url default verbatim. That endpoint is dead for this
		// binary, so normalise the known legacy value(s) to the golab
		// default. Persist immediately (still under the store lock):
		// throttled update checks never write settings back, so an
		// in-memory-only migration would leave the dead PyPI URL on disk
		// indefinitely (user-reported on v1.0.0). Best-effort: a failed
		// rewrite only logs — the returned settings are already migrated.
		// Custom URLs are untouched.
		out.UpdateURL = DefaultSettings().UpdateURL
		if err := writeJSON(s.path, out); err != nil {
			logx.Logger().Debug("state: persist legacy update_url migration failed", "error", err)
		}
	}
	return out, nil
}

// legacyPyPIUpdateURLs are the Python CLI's historical update_url defaults
// (https and http, each with or without a trailing slash in the wild).
var legacyPyPIUpdateURLs = []string{
	"https://pypi.org/pypi/google-colab-cli/json",
	"http://pypi.org/pypi/google-colab-cli/json",
}

// isLegacyPyPIUpdateURL reports whether u is one of the known legacy
// PyPI defaults, compared after trimming trailing slashes and whitespace,
// with scheme and host compared case-insensitively (path case-sensitively).
func isLegacyPyPIUpdateURL(u string) bool {
	t := strings.TrimRight(strings.TrimSpace(u), "/")
	for _, legacy := range legacyPyPIUpdateURLs {
		if equalFoldSchemeHost(t, legacy) {
			return true
		}
	}
	return false
}

// equalFoldSchemeHost compares two URLs with case-insensitive scheme and
// host but case-sensitive path (and anything after it).
func equalFoldSchemeHost(a, b string) bool {
	as, aRest, aOk := strings.Cut(a, "://")
	bs, bRest, bOk := strings.Cut(b, "://")
	if !aOk || !bOk || !strings.EqualFold(as, bs) {
		return false
	}
	aHost, aPath, _ := strings.Cut(aRest, "/")
	bHost, bPath, _ := strings.Cut(bRest, "/")
	return strings.EqualFold(aHost, bHost) && aPath == bPath
}

// Save persists settings atomically.
func (s *SettingsStore) Save(v Settings) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.locked(ctx, func() error { return writeJSON(s.path, v) })
}

// Update performs a read-modify-write under ONE lock acquisition: it loads
// the current settings (defaults when the file is missing), calls fn to
// mutate them, and writes the result back, all while holding the settings
// lock (mirroring Store.Put's read-under-lock). Callers must use Update
// rather than Load -> mutate -> Save across separate lock acquisitions, so
// concurrent processes cannot lose each other's changes by writing stale
// snapshots (P3-1). A nil fn is a no-op. fn must not call back into the
// store: the lock is already held.
func (s *SettingsStore) Update(fn func(*Settings)) error {
	if fn == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.locked(ctx, func() error {
		settings, err := s.loadLocked()
		if err != nil {
			return err
		}
		fn(&settings)
		return writeJSON(s.path, settings)
	})
}

// statStateFile validates a state file before it is read. A missing file is
// reported as os.ErrNotExist so callers keep their empty/default semantics;
// anything other than a regular, owner-only file is refused with
// ErrUnsafeFile. Lstat (not Stat) is required so symlinks are rejected instead
// of followed. All callers hold the corresponding store's flock.
func statStateFile(p string) (os.FileInfo, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: %s: symbolic link", ErrUnsafeFile, p)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s: not a regular file", ErrUnsafeFile, p)
	}
	// Self-heal legacy or hand-created files with group/other bits.
	if fi.Mode().Perm()&0o077 != 0 {
		if err := platform.MakePrivate(p); err != nil {
			return nil, err
		}
	}
	return fi, nil
}

// checkStateFileUnchanged closes the gap between Lstat and ReadFile: the path
// must still resolve to the same inode, and still be a private regular file,
// after the bytes have been read. Refuse before self-healing — never chmod a
// path that has not just been re-validated.
func checkStateFileUnchanged(p string, before os.FileInfo) error {
	after, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s: changed during read", ErrUnsafeFile, p)
	}
	if err != nil {
		return err
	}
	if after.Mode()&os.ModeSymlink != 0 || !after.Mode().IsRegular() || !os.SameFile(before, after) {
		return fmt.Errorf("%w: %s: changed during read", ErrUnsafeFile, p)
	}
	if after.Mode().Perm()&0o077 != 0 {
		return platform.MakePrivate(p)
	}
	return nil
}

func readSessions(p string) (map[string]Session, error) {
	fi, err := statStateFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]Session{}, nil
	}
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]Session{}, nil
	}
	if err != nil {
		return nil, err
	}
	if err := checkStateFileUnchanged(p, fi); err != nil {
		return nil, err
	}
	if isEmptyOrNullState(b) {
		// B-02: an existing but empty/null file is corrupt, never an empty
		// store. Only a missing file (handled above) means empty.
		return nil, fmt.Errorf("%w: %s: empty, null or {} state file", ErrCorrupt, p)
	}
	// tier6 hunk: decode the additive schema_version key without treating it
	// as a session. The version type itself lives in schema.go.
	var file sessionFile
	if err := json.Unmarshal(b, &file); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrCorrupt, p, err)
	}
	if file.Sessions == nil {
		file.Sessions = map[string]Session{}
	}
	return file.Sessions, nil
}

// isEmptyOrNullState reports whether b carries no usable state value:
// zero length, whitespace only, the literal `null`, or the literal empty
// object `{}` (B-02, extended by the v1.0.0 pre-release scan item B). For
// an EXISTING state file any of these is corruption (ErrCorrupt), never
// an empty store or defaults — "a corrupt file aborts, never resets". A
// missing file is handled by callers before this check and alone means
// empty/defaults. Neither sessions nor settings files are ever written
// as `{}` by golab (the sessions file always carries its schema/sessions
// keys; settings always marshal enable_update_check), matching the
// known-hosts store, which has always rejected `{}` the same way;
// extending this helper also extends refreshBackup's guard, so a `{}`
// main file can no longer overwrite the last good .bak.
func isEmptyOrNullState(b []byte) bool {
	t := strings.TrimSpace(string(b))
	return t == "" || t == "null" || t == "{}"
}

// syncParentDir flushes the directory entry created by os.Rename. Without it
// the data file can survive a crash while the rename that published it does
// not, leaving the old file (or nothing) at p.
func syncParentDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// refreshBackup replaces bak with a copy of the file currently at p.
//
// Defence in depth (B-02): if p is missing, unreadable, empty, `null` or
// `{}`, the existing backup is left untouched — the good .bak must never be overwritten
// by a truncated file (e.g. on the SettingsStore.Save path, which writes
// without reading first).
//
// The refreshed backup is hard-linked to a temporary sibling name and then
// atomically renamed over bak (platform.ReplaceAtomic never pre-deletes the
// destination), so a crash mid-refresh cannot leave the store with no .bak
// at all — the previous remove-then-link sequence had exactly that window.
// os.Link fails with EEXIST against an existing name, which is why the
// temporary sibling is used (it also keeps the backup refreshed on every
// write, H-08). If hard-linking is unavailable (e.g. cross-device or a
// filesystem without link support), fall back to copying the bytes through
// the shared atomic-write helper. Callers hold the store lock, so the fixed
// temporary sibling name cannot collide with a concurrent refresh.
func refreshBackup(p, bak string) {
	data, err := os.ReadFile(p)
	if err != nil || isEmptyOrNullState(data) {
		return
	}
	tmpBak := bak + ".tmp"
	_ = os.Remove(tmpBak)
	if err := os.Link(p, tmpBak); err == nil {
		if err := platform.ReplaceAtomic(tmpBak, bak); err == nil {
			if err := platform.MakePrivate(bak); err != nil {
				logx.Logger().Debug("state: MakePrivate on backup failed", "error", err)
			}
			return
		}
		_ = os.Remove(tmpBak)
	}
	if err := platform.WriteFileAtomic(bak, data, 0o600); err == nil {
		if err := platform.MakePrivate(bak); err != nil {
			logx.Logger().Debug("state: MakePrivate on backup failed", "error", err)
		}
	}
}

// writeJSON writes to a temp file in the same directory, fsyncs, keeps a .bak
// of the previous good file and renames into place.
func writeJSON(p string, v any) error {
	return writeJSONWithDirSync(p, v, syncParentDir)
}

// writeJSONWithDirSync is writeJSON with an injectable parent-dir sync, used
// by tests to observe the rename durability step.
func writeJSONWithDirSync(p string, v any, syncDir func(string) error) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	dir := filepath.Dir(p)
	f, err := os.CreateTemp(dir, ".golab-tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if _, err := os.Stat(p); err == nil {
		refreshBackup(p, p+".bak")
	}
	if err := platform.ReplaceAtomic(tmp, p); err != nil {
		return err
	}
	// Owner-only perms are part of the write contract (the file holds
	// runtime tokens): surface a MakePrivate failure instead of silently
	// leaving the state file at whatever mode the temp file inherited
	// (security scan N-01).
	if err := platform.MakePrivate(p); err != nil {
		return err
	}
	// Best effort: the data file is already durable, and some filesystems
	// (notably on Windows) refuse to fsync a directory handle. A failure here
	// must not turn an otherwise successful write into an error.
	if syncDir != nil {
		_ = syncDir(dir)
	}
	return nil
}

// ValidateName enforces docs/03 §6 (fixes the path-traversal defect D-2).
// The rule itself lives in the leaf package internal/namecheck (B-13) so
// the history logger can validate names without importing this store
// package; this wrapper keeps the state API and every existing caller
// unchanged, with identical semantics.
func ValidateName(name string) error {
	return namecheck.ValidateName(name)
}
