// Portions derived from google-colab-cli, © Google LLC, Apache-2.0; modified.
//
// Token-store tests port the storage half of upstream tests/test_auth.py and
// the file-permission intent of tests/test_local_credentials.py. They use the
// in-memory keyring and a temporary config directory only.
package auth

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

func newTestTieredStore(t *testing.T, kr KeyringBackend, stderr io.Writer) (*tieredStore, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, OAuthTokenFileName)
	st := &tieredStore{
		kr:      kr,
		file:    newFileStore(path),
		path:    path,
		stderr:  stderr,
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		timeout: 20 * time.Millisecond,
	}
	return st, path
}

// Ports upstream test_get_credentials_keyring_timeout_falls_back_to_remote_flow:
// a keyring call that hangs beyond the probe timeout must fall back, and the
// probe result is cached for the lifetime of the process (ADR-006). The fallback
// is routine, so an ordinary read-only command must stay silent on stderr.
func TestKeyringProbeTimeoutIsCached(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	kr := &memKeyring{data: map[string]string{}, blockGet: block}
	stderr := &bytes.Buffer{}
	st, _ := newTestTieredStore(t, kr, stderr)

	for i := 0; i < 2; i++ {
		if _, err := st.Load(); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("Load %d error = %v; want file-tier not-exist", i, err)
		}
	}
	kr.mu.Lock()
	gets := kr.gets
	kr.mu.Unlock()
	if gets != 1 {
		t.Fatalf("keyring probed %d times; want once (cached per process)", gets)
	}
	if stderr.String() != "" {
		t.Fatalf("file fallback must not emit a default stderr notice: %q", stderr.String())
	}
}

// Ports upstream test_files_are_private_to_the_user (fresh and was-0644): the
// file fallback is always created owner-only.
func TestFileStoreIsPrivate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", OAuthTokenFileName)
	fs := newFileStore(path)

	if err := fs.Save([]byte("secret-blob")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Windows reports 0666 regardless of chmod; ACLs are the real control there.
	if got := info.Mode().Perm(); goruntime.GOOS != "windows" && got != 0o600 {
		t.Fatalf("mode = %o, want 600", got)
	}
	dinfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if got := dinfo.Mode().Perm(); goruntime.GOOS != "windows" && got != 0o700 {
		t.Fatalf("dir mode = %o, want 700", got)
	}
	b, err := fs.Load()
	if err != nil || string(b) != "secret-blob" {
		t.Fatalf("Load = %q, %v", b, err)
	}
	// Re-saving over a 0644 file must restore owner-only permissions.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := fs.Save([]byte("secret-blob-2")); err != nil {
		t.Fatal(err)
	}
	info, _ = os.Stat(path)
	if got := info.Mode().Perm(); goruntime.GOOS != "windows" && got != 0o600 {
		t.Fatalf("mode after re-save = %o, want 600", got)
	}
	if err := fs.Delete(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file still present after Delete: %v", err)
	}
}

// Ports upstream test_keyring_save_failure_warns_on_stderr: a failing keyring
// write still falls back to the 0600 file, but the tier hint is debug-only —
// the save itself succeeded, so there is no error to warn about by default.
func TestTieredStoreSaveFallbackQuietByDefault(t *testing.T) {
	kr := &memKeyring{data: map[string]string{}, setErr: fmt.Errorf("no backend")}
	stderr := &bytes.Buffer{}
	st, path := newTestTieredStore(t, kr, stderr)

	for i := 0; i < 2; i++ {
		if err := st.Save([]byte("blob")); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "blob" {
		t.Fatalf("file fallback did not receive the blob: %q, %v", b, err)
	}
	if stderr.String() != "" {
		t.Fatalf("failing keyring write must not emit a default stderr notice: %q", stderr.String())
	}
}

// The keyring fallback is routine (many hosts have no session bus), so the
// human-facing hint is gated behind debug logging (COLAB_DEBUG=1). The debug
// log entry is always recorded, so the diagnosis is never lost.
func TestKeyringFallbackNoticeOnlyInDebug(t *testing.T) {
	kr := &memKeyring{data: map[string]string{}, getErr: fmt.Errorf("no recommended backend")}

	// Default (info-level) logger: no stderr noise for an ordinary command.
	stderr := &bytes.Buffer{}
	st, _ := newTestTieredStore(t, kr, stderr)
	if _, err := st.Load(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load error = %v; want file-tier not-exist", err)
	}
	if stderr.String() != "" {
		t.Fatalf("default mode emitted a keyring notice: %q", stderr.String())
	}

	// Debug-level logger (COLAB_DEBUG=1): show the hint once, keep the reason.
	debugLog := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(debugLog, &slog.HandlerOptions{Level: slog.LevelDebug}))
	debugStderr := &bytes.Buffer{}
	dbg, path := newTestTieredStore(t, kr, debugStderr)
	dbg.logger = logger
	if _, err := dbg.Load(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("debug Load error = %v; want file-tier not-exist", err)
	}
	msg := debugStderr.String()
	if n := strings.Count(msg, "[colab]"); n != 1 {
		t.Fatalf("got %d notices: %q", n, msg)
	}
	if !strings.Contains(msg, "keyring") || !strings.Contains(msg, "--auth=adc") || !strings.Contains(msg, path) {
		t.Fatalf("debug notice lacks reason/advice/path: %q", msg)
	}
	if !strings.Contains(debugLog.String(), "keyring tier unavailable") ||
		!strings.Contains(debugLog.String(), "no recommended backend") {
		t.Fatalf("debug log lost the keyring reason: %q", debugLog.String())
	}
}

// The keyring tier uses the exact upstream service/user pair (doc 02 §1.1).
func TestKeyringTierUsesUpstreamIdentity(t *testing.T) {
	kr := &memKeyring{data: map[string]string{}}
	st, _ := newTestTieredStore(t, kr, io.Discard)
	if err := st.Save([]byte("blob")); err != nil {
		t.Fatal(err)
	}
	kr.mu.Lock()
	v, ok := kr.data[KeyringService+"\x00"+KeyringUser]
	kr.mu.Unlock()
	if !ok || v != "blob" {
		t.Fatalf("keyring entry = %q (found=%v); service=%q user=%q", v, ok, KeyringService, KeyringUser)
	}

	if err := st.Delete(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Load(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load after Delete = %v; want not-exist", err)
	}
}

// Ports the cross-process locking intent of state.Store.locked (§4.9): a
// concurrent refresh in another process must not interleave with Save. A Save
// made while another writer holds the token-file lock has to wait, not write.
func TestFileStoreSaveHonoursCrossProcessLock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, OAuthTokenFileName)
	fs := newFileStore(path)

	// Simulate another process holding the token-file lock.
	lock := flock.New(path + ".lock")
	ok, err := lock.TryLock()
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("could not acquire simulated cross-process lock")
	}

	done := make(chan error, 1)
	go func() { done <- fs.Save([]byte(`{"refresh_token":"rotated"}`)) }()

	select {
	case err := <-done:
		t.Fatalf("Save completed while another writer held the lock: %v", err)
	case <-time.After(100 * time.Millisecond):
		// Expected: Save is waiting for the lock.
	}

	if err := lock.Unlock(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Save after lock release: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Save did not complete after the lock was released")
	}

	b, err := fs.Load()
	if err != nil || string(b) != `{"refresh_token":"rotated"}` {
		t.Fatalf("Load = %q, %v", b, err)
	}
}

// Two concurrent refreshes must leave exactly one complete, valid token blob
// (no torn/interleaved write) and keep the file owner-only.
func TestFileStoreConcurrentSavesYieldOneValidBlob(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, OAuthTokenFileName)
	fs := newFileStore(path)

	const blobA = `{"refresh_token":"rotated-A","token_type":"Bearer"}`
	const blobB = `{"refresh_token":"rotated-B","token_type":"Bearer"}`

	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, blob := range []string{blobA, blobB} {
		wg.Add(1)
		go func(b string) {
			defer wg.Done()
			<-start
			errs <- fs.Save([]byte(b))
		}(blob)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Save: %v", err)
		}
	}

	b, err := fs.Load()
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != blobA && string(b) != blobB {
		t.Fatalf("final blob is neither saved value (torn write?): %q", b)
	}
	s, err := decodeStored(b)
	if err != nil || s.RefreshToken.Reveal() == "" {
		t.Fatalf("final blob is not a valid token: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if goruntime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", info.Mode().Perm())
	}
}

// P3-2 regression: Delete must drop bytes cached by probe(), or a later
// Load on the same store resurrects the deleted credential.
func TestTieredStoreDeleteClearsCachedProbeData(t *testing.T) {
	kr := &memKeyring{data: map[string]string{}}
	_ = kr.Set(KeyringService, KeyringUser, `{"refresh_token":"probe-cached"}`)
	st, _ := newTestTieredStore(t, kr, io.Discard)
	st.probe()
	if len(st.probeData) == 0 {
		t.Fatal("setup: probe did not cache keyring bytes")
	}
	if err := st.Delete(); err != nil {
		t.Fatal(err)
	}
	data, err := st.Load()
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load after Delete = %q, %v; want no credential", data, err)
	}
	if len(data) != 0 {
		t.Fatalf("Load after Delete resurrected %q", data)
	}
}

// P3-1 regression: Save must invalidate probe-cached bytes, or a later
// Load on the same store returns the stale pre-Save credential. (The CLI
// path always Loads before saving; embedders that Save-then-Load hit this.)
func TestTieredStoreSaveClearsCachedProbeData(t *testing.T) {
	kr := &memKeyring{data: map[string]string{}}
	_ = kr.Set(KeyringService, KeyringUser, `{"refresh_token":"A"}`)
	st, _ := newTestTieredStore(t, kr, io.Discard)
	st.probe()
	if len(st.probeData) == 0 {
		t.Fatal("setup: probe did not cache keyring bytes")
	}
	if err := st.Save([]byte(`{"refresh_token":"B"}`)); err != nil {
		t.Fatal(err)
	}
	data, err := st.Load()
	if err != nil {
		t.Fatalf("Load after Save: %v", err)
	}
	if string(data) != `{"refresh_token":"B"}` {
		t.Fatalf("Load after Save = %q, want the just-saved credential (stale probe cache resurrected)", data)
	}
}

// P3-1: probeData access is mutex-guarded, so concurrent Load/Save/Delete
// from the oauth2 transport goroutines is race-free and converges on the
// last Save. Run under -race in CI (make check).
func TestTieredStoreConcurrentSaveLoadDelete(t *testing.T) {
	kr := &memKeyring{data: map[string]string{}}
	_ = kr.Set(KeyringService, KeyringUser, `{"refresh_token":"seed"}`)
	st, _ := newTestTieredStore(t, kr, io.Discard)
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				_ = st.Save([]byte(fmt.Sprintf(`{"refresh_token":"v%d-%d"}`, n, i)))
				_, _ = st.Load()
				if i%5 == 0 {
					_ = st.Delete()
				}
			}
		}(g)
	}
	wg.Wait()
	const final = `{"refresh_token":"final"}`
	if err := st.Save([]byte(final)); err != nil {
		t.Fatal(err)
	}
	data, err := st.Load()
	if err != nil {
		t.Fatalf("Load after concurrent churn: %v", err)
	}
	if string(data) != final {
		t.Fatalf("Load = %q, want %q", data, final)
	}
}

// P3-6 regression: a keyring Set that blocks past the timeout is abandoned
// by Save (file fallback), but its goroutine owns writeMu until the Set
// actually returns. A Delete initiated meanwhile must block until the late
// Set(A) lands, then proceed — final state deleted, no resurrection.
func TestTieredStoreLateSetCannotResurrectAfterDelete(t *testing.T) {
	block := make(chan struct{})
	release := sync.OnceFunc(func() { close(block) })
	defer release()
	kr := &memKeyring{
		data:       map[string]string{},
		blockSet:   block,
		setEntered: make(chan struct{}, 1),
	}
	st, _ := newTestTieredStore(t, kr, io.Discard)

	// Save(A) times out against the wedged keyring and falls back to file.
	if err := st.Save([]byte("A")); err != nil {
		t.Fatalf("Save(A) after keyring timeout: %v; want file fallback success", err)
	}
	select {
	case <-kr.setEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("keyring Set was never entered")
	}
	if b, err := st.file.Load(); err != nil || string(b) != "A" {
		t.Fatalf("file fallback = %q, %v; want A", b, err)
	}

	done := make(chan error, 1)
	go func() { done <- st.Delete() }()
	select {
	case err := <-done:
		t.Fatalf("Delete completed (%v) before the late Set(A) settled; want it to block behind the abandoned write", err)
	case <-time.After(150 * time.Millisecond):
	}

	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Delete after late Set settled: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Delete did not complete after the late Set settled")
	}
	if got := kr.value(); got != "" {
		t.Fatalf("keyring value = %q after Delete; want deleted (late Set resurrected it)", got)
	}
	if _, err := st.Load(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load after Delete = %v; want no credential in either tier", err)
	}
}

// P3-6 regression (ordering): Save(B) initiated while an earlier Save(A)'s
// keyring write is still abandoned-blocked must wait for A to settle and
// then land after it — final keyring value B, never A overwritten late.
func TestTieredStoreLateSetDoesNotRunAfterLaterSave(t *testing.T) {
	block := make(chan struct{})
	release := sync.OnceFunc(func() { close(block) })
	defer release()
	kr := &memKeyring{
		data:       map[string]string{},
		blockSet:   block,
		setEntered: make(chan struct{}, 1),
	}
	st, _ := newTestTieredStore(t, kr, io.Discard)

	if err := st.Save([]byte("A")); err != nil {
		t.Fatalf("Save(A) after keyring timeout: %v; want file fallback success", err)
	}
	select {
	case <-kr.setEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("keyring Set was never entered")
	}

	done := make(chan error, 1)
	go func() { done <- st.Save([]byte("B")) }()
	select {
	case err := <-done:
		t.Fatalf("Save(B) completed (%v) before the late Set(A) settled; want it to block behind the abandoned write", err)
	case <-time.After(150 * time.Millisecond):
	}

	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Save(B) after late Set settled: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Save(B) did not complete after the late Set settled")
	}
	if got := kr.value(); got != "B" {
		t.Fatalf("keyring value = %q; want B (late Set(A) must not overwrite the ordered Save(B))", got)
	}
	kr.mu.Lock()
	sets := kr.sets
	kr.mu.Unlock()
	if sets != 2 {
		t.Fatalf("keyring Sets = %d; want 2 (A settled, then B)", sets)
	}
}

// A symlinked token file must be refused (§4.10): following it would let a
// planted link redirect the token read to attacker-controlled content.
func TestFileStoreLoadRejectsSymlink(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, OAuthTokenFileName)
	target := filepath.Join(dir, "elsewhere.json")
	if err := os.WriteFile(target, []byte(`{"refresh_token":"planted"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	fs := newFileStore(path)
	if _, err := fs.Load(); err == nil {
		t.Fatal("Load followed a symlinked token file; want refusal")
	} else if !errors.Is(err, ErrUnsafeTokenFile) {
		t.Fatalf("Load error = %v; want ErrUnsafeTokenFile", err)
	}
}

// A world-readable token file is self-healed on load (§4.10): re-apply
// MakePrivate so the owner-only invariant holds without locking the user out.
func TestFileStoreLoadCorrectsLooseMode(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("mode bits are not authoritative on Windows")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, OAuthTokenFileName)
	const blob = `{"refresh_token":"x"}`
	if err := os.WriteFile(path, []byte(blob), 0o644); err != nil {
		t.Fatal(err)
	}
	fs := newFileStore(path)
	b, err := fs.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if string(b) != blob {
		t.Fatalf("Load = %q, want %q", b, blob)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("mode after Load = %o, want 600", got)
	}
}
