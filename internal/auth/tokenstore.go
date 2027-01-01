// Portions derived from google-colab-cli, © Google LLC, Apache-2.0; modified.
package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/gofrs/flock"
	"github.com/zalando/go-keyring"

	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/platform"
)

// Real OS keyring adapter. The 5 s bound is applied by tieredStore, because
// go-keyring's D-Bus helpers do not accept a context.
type realKeyring struct{}

func (realKeyring) Get(service, user string) (string, error) {
	return keyring.Get(service, user)
}
func (realKeyring) Set(service, user, value string) error {
	return keyring.Set(service, user, value)
}
func (realKeyring) Delete(service, user string) error {
	return keyring.Delete(service, user)
}

var errKeyringTimeout = errors.New("OS keyring probe timed out")

// ErrUnsafeTokenFile means the token file exists but is not a safe owner-only
// regular file (symlink, directory, FIFO, or a mode that exposes the blob).
var ErrUnsafeTokenFile = errors.New("unsafe token file")

// withStringTimeout bounds a blocking keyring read. A helper thread that is
// stuck in D-Bus may outlive the deadline; it reports to a buffered channel
// and cannot block process exit (same approach as upstream's daemon thread).
func withStringTimeout(timeout time.Duration, fn func() (string, error)) (string, error) {
	type result struct {
		v   string
		err error
	}
	ch := make(chan result, 1)
	go func() {
		v, err := fn()
		ch <- result{v, err}
	}()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-t.C:
		return "", errKeyringTimeout
	}
}

// withKeyringWriteTimeout bounds a blocking keyring write (Set/Delete)
// and serialises it against every other keyring write on this store
// (P3-6). go-keyring accepts no context, so the call runs on a goroutine
// that cannot be cancelled once started; a timed-out write therefore
// still lands eventually. To stop that late write resurrecting a
// superseded or deleted credential, ownership of writeMu transfers to
// the goroutine on timeout: the caller returns errKeyringTimeout (and
// Save/Delete fall back to the file tier), but the mutex stays held
// until fn actually returns, so a subsequent Save/Delete blocks at its
// own withKeyringWriteTimeout until the late write settles and the
// operations land in initiation order. Exactly one unlock happens — by
// the caller when fn completes inside the timeout, otherwise by the
// goroutine when fn settles — guarded by unlockOnce. A permanently
// wedged keyring therefore blocks later writes for the process lifetime;
// that is deliberate (the first write's file fallback has already
// landed), and single-shot CLI processes exit regardless.
//
// Lock ordering: writeMu is acquired here, before any keyring I/O, and
// probeMu is never held while acquiring it. probe() and the probe-cache
// helpers take probeMu only (released before any writeMu acquisition),
// and Save/Delete take probeMu (clear) only before acquiring writeMu or
// after this call returns — so the order is writeMu -> probeMu at most
// and never inverted. Load's keyring read (withStringTimeout) is not
// serialised: reads cannot resurrect anything, and the probe-cache
// invalidation in Save/Delete keeps them honest.
func (s *tieredStore) withKeyringWriteTimeout(fn func() error) error {
	s.writeMu.Lock()
	var unlockOnce sync.Once
	unlock := func() { unlockOnce.Do(func() { s.writeMu.Unlock() }) }
	ch := make(chan error, 1)
	go func() {
		err := fn()
		ch <- err // buffered: never blocks, even after a timeout return
		unlock()  // goroutine owns the unlock when the write settles late
	}()
	t := time.NewTimer(s.timeout)
	defer t.Stop()
	select {
	case err := <-ch:
		unlock()
		return err
	case <-t.C:
		return errKeyringTimeout
	}
}

// tieredStore implements ADR-006: OS keyring, then an owner-only file in the
// config dir. The availability probe happens once per store instance (one
// provider per CLI process) with a hard timeout.
type tieredStore struct {
	kr      KeyringBackend
	user    string // keyring user; empty keeps the legacy KeyringUser constant
	file    TokenStore
	path    string
	stderr  io.Writer
	logger  *slog.Logger
	timeout time.Duration

	probeOnce sync.Once
	available bool
	probeErr  error // why the probe failed (nil when available); read by ClearToken after probe()
	// probeData caches the keyring bytes read by probe() so the first Load
	// need not re-read the keyring. Every access goes through probeMu:
	// Load/Save/Delete may run concurrently (oauth2 transport goroutines),
	// and the cache must never resurrect a superseded or deleted credential
	// (P3-1). available/probeErr are written only inside probeOnce.Do and
	// read only after probe() returns, so sync.Once synchronises them.
	probeMu    sync.Mutex
	probeData  []byte
	noticeOnce sync.Once
	// writeMu serialises keyring writes (Set/Delete) across Save, Delete
	// and ClearToken. It is held by withKeyringWriteTimeout; on a timeout
	// the abandoned goroutine keeps holding it until its write settles, so
	// contradicting operations initiated meanwhile block and then land in
	// order (P3-6). Lock order: writeMu before probeMu, never inverted;
	// probe() takes probeMu only. See withKeyringWriteTimeout.
	writeMu sync.Mutex
}

// takeProbeData returns and clears the probe-cached bytes.
func (s *tieredStore) takeProbeData() []byte {
	s.probeMu.Lock()
	defer s.probeMu.Unlock()
	data := s.probeData
	s.probeData = nil
	return data
}

// clearProbeData drops the probe-cached bytes so a later Load re-reads the
// underlying tier instead of resurrecting superseded credential material.
func (s *tieredStore) clearProbeData() {
	s.probeMu.Lock()
	defer s.probeMu.Unlock()
	s.probeData = nil
}

// keyringUser returns the account-specific user, falling back to the legacy
// constant for stores built directly by tests or older callers.
func (s *tieredStore) keyringUser() string {
	if s.user == "" {
		return KeyringUser
	}
	return s.user
}

func (s *tieredStore) probe() {
	s.probeOnce.Do(func() {
		v, err := withStringTimeout(s.timeout, func() (string, error) {
			return s.kr.Get(KeyringService, s.keyringUser())
		})
		switch {
		case err == nil:
			s.available = true
			s.probeMu.Lock()
			s.probeData = []byte(v)
			s.probeMu.Unlock()
		case errors.Is(err, keyring.ErrNotFound):
			// The backend answered: it is usable, just empty.
			s.available = true
		default:
			s.available = false
			s.probeErr = err
			s.notice(err)
		}
	})
}

// notice records the keyring tier fallback. A missing OS keyring is routine on
// hosts without a session bus, not an auth failure, so the human-facing hint is
// debug-only (COLAB_DEBUG=1); the debug log entry is always written so the
// diagnosis survives in colab.log. Genuine failures (corrupt/refresh/save) are
// reported by oauth2Provider.notice and stay visible by default.
func (s *tieredStore) notice(err error) {
	s.noticeOnce.Do(func() {
		if s.logger != nil {
			msg := ""
			if err != nil {
				msg = logx.Redact(err.Error())
			}
			s.logger.Debug("oauth2: keyring tier unavailable", "error", msg)
			if s.logger.Enabled(context.Background(), slog.LevelDebug) {
				fmt.Fprintf(s.stderr, "[colab] OS keyring unavailable; using owner-only token file %s. Use --auth=adc to avoid token storage.\n", s.path)
			}
		}
	})
}

func (s *tieredStore) Load() ([]byte, error) {
	s.probe()
	if s.available {
		if data := s.takeProbeData(); data != nil {
			return data, nil
		}
		v, err := withStringTimeout(s.timeout, func() (string, error) {
			return s.kr.Get(KeyringService, s.keyringUser())
		})
		switch {
		case err == nil:
			return []byte(v), nil
		case errors.Is(err, keyring.ErrNotFound):
			return s.file.Load()
		default:
			s.notice(err)
			return s.file.Load()
		}
	}
	return s.file.Load()
}

func (s *tieredStore) Save(data []byte) error {
	s.probe()
	if s.available {
		err := s.withKeyringWriteTimeout(func() error {
			return s.kr.Set(KeyringService, s.keyringUser(), string(data))
		})
		if err == nil {
			// The probe cache still holds the previous credential bytes;
			// drop them so the next Load returns the value just saved (P3-1).
			s.clearProbeData()
			return nil
		}
		s.notice(err)
	}
	if err := s.file.Save(data); err != nil {
		return err
	}
	s.clearProbeData()
	return nil
}

func (s *tieredStore) Delete() error {
	s.probe()
	// Drop probe-cached keyring bytes: a later Load on this store must not
	// resurrect a deleted credential from the cache (P3-2).
	s.clearProbeData()
	var firstErr error
	if s.available {
		firstErr = s.withKeyringWriteTimeout(func() error {
			return s.kr.Delete(KeyringService, s.keyringUser())
		})
		if errors.Is(firstErr, keyring.ErrNotFound) {
			firstErr = nil
		}
	}
	if err := s.file.Delete(); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// fileStore keeps a single owner-only JSON blob with atomic replacement.
// All three operations take the same cross-process lock as state.Store so a
// refresh in another process cannot race a write or read of the token file.
type fileStore struct {
	path string
}

func newFileStore(path string) *fileStore { return &fileStore{path: path} }

// locked mirrors internal/state's flock pattern. The parent directory is
// created before taking the lock so the lock file itself can be created on a
// first-ever Save. The lock file carries no secret material.
func (f *fileStore) locked(ctx context.Context, fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return err
	}
	lock := flock.New(f.path + ".lock")
	ok, err := lock.TryLockContext(ctx, 50*time.Millisecond)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("timed out acquiring token file lock for %s: %w", f.path, err)
		}
		return err
	}
	if !ok {
		return fmt.Errorf("timed out acquiring token file lock for %s", f.path)
	}
	defer func() { _ = lock.Unlock() }()
	return fn()
}

func (f *fileStore) Load() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var out []byte
	err := f.locked(ctx, func() error {
		var err error
		out, err = f.loadLocked()
		return err
	})
	return out, err
}

// readPrivateFile reads a credential file with the same symlink/FIFO and
// TOCTOU refusal as the token store. It is shared by the legacy token.json
// import path so the one-time migration cannot be fed by a planted symlink.
//
// BE-03: the file is opened with O_NOFOLLOW and type-checked on the open
// descriptor (platform.OpenNoFollow), so a symlink or FIFO swapped in
// between a path check and the open is refused by the kernel instead of
// being read. The path is still re-checked afterwards so a replacement that
// lands after the open is noticed too. No token bytes ever reach an error.
func readPrivateFile(path string) ([]byte, error) {
	data, _, err := platform.ReadPrivateFile(path)
	if err != nil {
		if errors.Is(err, platform.ErrNotRegular) {
			return nil, fmt.Errorf("%w: %s is not a regular file", ErrUnsafeTokenFile, path)
		}
		if errors.Is(err, platform.ErrChangedDuringRead) {
			return nil, fmt.Errorf("%w: %s changed while being read", ErrUnsafeTokenFile, path)
		}
		if runtime.GOOS != "windows" && errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("%w: %s is a symlink", ErrUnsafeTokenFile, path)
		}
		return nil, err
	}
	if err := platform.MakePrivate(path); err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" {
		final, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if got := final.Mode().Perm(); got&0o077 != 0 {
			return nil, fmt.Errorf("%w: %s mode %o is not owner-only", ErrUnsafeTokenFile, path, got)
		}
	}
	return data, nil
}

// loadLocked refuses a token path that is not a regular owner-owned file.
// Reading through a symlink (or from a FIFO/device) would let a planted path
// supply arbitrary credential material. The mode is validated and repaired
// after a successful read so a loose file is self-healed rather than leaving
// the user signed out. No token bytes ever reach an error or log.
func (f *fileStore) loadLocked() ([]byte, error) {
	return readPrivateFile(f.path)
}

func (f *fileStore) Save(data []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return f.locked(ctx, func() error { return f.saveLocked(data) })
}

func (f *fileStore) saveLocked(data []byte) error {
	// Shared atomic write (SEC-07): temp in the same dir + fsync +
	// Windows-safe replace without pre-deleting the target + parent-dir
	// fsync. The helper chmods the temp file before the rename, so the
	// published token file is owner-only.
	if err := platform.WriteFileAtomic(f.path, data, 0o600); err != nil {
		return err
	}
	// Defensive: some filesystems ignore the temp file's mode on rename.
	// BE-04: MakePrivate, not a bare Chmod — on Windows the owner-only
	// guarantee is a DACL (F-06), which a mode bit cannot express.
	return platform.MakePrivate(f.path)
}

func (f *fileStore) Delete() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return f.locked(ctx, f.deleteLocked)
}

func (f *fileStore) deleteLocked() error {
	err := os.Remove(f.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
