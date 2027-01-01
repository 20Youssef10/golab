package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

// Extraction failures are typed so callers can branch on them with errors.Is.
// They are declared here (rather than errors.go) to keep this fix local to the
// install path; verification sentinels are unchanged.
var (
	ErrInvalidArchive          = errors.New("release archive is not a valid tar.gz")
	ErrUnsafeArchivePath       = errors.New("release archive has an unsafe member path")
	ErrUnexpectedArchiveMember = errors.New("release archive has an unexpected member type")
	ErrBinaryNotFound          = errors.New("release archive has no executable")
	ErrDuplicateBinary         = errors.New("release archive has more than one executable")
	ErrEmptyBinary             = errors.New("release archive executable is empty")
)

// executablePath locates the binary a self-update replaces. It is a variable
// so tests can redirect the install into a temporary file without overwriting
// the running test binary; production always uses os.Executable. This mirrors
// the trustedMaterialLoader seam in trust.go and is never exposed via Config,
// so callers cannot redirect a real update.
var executablePath = os.Executable

// Update-lock bounds (P3-5). replaceBinary holds the lock only for the local
// temp-write + rename swap (network fetch and verification happen before it),
// so 30 s is generous headroom for a slow fsync; a second updater either
// serialises behind the first within that bound or fails cleanly. CleanupOld
// runs at every startup, so its bound is shorter: the swap window it races
// is sub-second, and on timeout it refuses to delete rather than blocking
// startup indefinitely.
const (
	replaceBinaryLockTimeout = 30 * time.Second
	cleanupOldLockTimeout    = 10 * time.Second
)

// updateLockPath is the exclusive-flock file held for the whole binary swap.
// It sits beside the executable (target + ".lock", the same convention as
// internal/state and internal/history) and is deliberately left in place
// after Unlock: unlinking a flock file races with another process that has
// already opened the old inode and would let two updaters lock different
// inodes concurrently. gofrs/flock creates it 0600 and empty.
func updateLockPath(target string) string { return target + ".lock" }

// acquireUpdateLock takes the exclusive update lock for target, mirroring
// internal/state's locked() pattern (TryLockContext, 50 ms retry). The caller
// must Unlock. A timeout is a clean error, never a silent proceed-unlocked.
func acquireUpdateLock(target string, timeout time.Duration) (*flock.Flock, error) {
	lock := flock.New(updateLockPath(target))
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	ok, err := lock.TryLockContext(ctx, 50*time.Millisecond)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("timed out acquiring update lock for %s: %w", target, err)
		}
		return nil, fmt.Errorf("acquire update lock for %s: %w", target, err)
	}
	if !ok {
		return nil, fmt.Errorf("timed out acquiring update lock for %s", target)
	}
	return lock, nil
}

// syncFile is the fsync seam used by replaceBinary. It is a variable so tests
// can assert the durability ordering (temp file synced before the rename,
// parent directory synced after) without relying on real disk behaviour.
// Production always calls File.Sync, including on a directory handle.
var syncFile = func(f *os.File) error { return f.Sync() }

// VerifyAndInstall downloads, verifies and installs a release. Verification
// (checksum AND cosign keyless signature bound to the pinned identity) is
// mandatory and happens before any filesystem mutation. A downgrade and any
// missing verification material are rejected before any network request.
func VerifyAndInstall(ctx context.Context, cfg Config, rel *Release) error {
	if rel == nil || rel.Version == "" || rel.URL == "" {
		return ErrBadRelease
	}
	if err := verifyNotDowngrade(cfg.CurrentVersion, rel.Version); err != nil {
		return err
	}
	if strings.TrimSpace(rel.Checksum) == "" {
		return ErrMissingChecksum
	}
	if strings.TrimSpace(rel.SignatureURL) == "" {
		return ErrMissingSignature
	}
	if strings.TrimSpace(rel.SBOMURL) == "" {
		return ErrMissingSBOM
	}

	artifact, err := getBytes(ctx, httpClient(cfg), rel.URL, maxArtifact)
	if err != nil {
		return err
	}
	if err := verifyArtifact(ctx, cfg, artifact, rel); err != nil {
		return err
	}
	sbomBundle, err := getBytes(ctx, httpClient(cfg), rel.SBOMURL, maxBundleBytes)
	if err != nil {
		return fmt.Errorf("fetch SBOM attestation: %w", err)
	}
	cfg.ReleaseVersion = rel.Version // same exact-tag identity as the signature (UPD-02)
	if err := verifySBOM(ctx, cfg, artifact, sbomBundle); err != nil {
		return err
	}

	// All verification above binds to the ARCHIVE bytes. Extraction happens
	// only afterwards and must never re-derive the signed digest from the
	// embedded executable: doing so would let an attacker swap the binary
	// inside an otherwise correctly signed release.
	binary, err := extractBinary(artifact, runtime.GOOS, maxArtifact)
	if err != nil {
		return err
	}

	target, err := executablePath()
	if err != nil {
		return fmt.Errorf("locate running executable: %w", err)
	}
	// Preserve the installed file's mode instead of forcing 0755: a
	// system-managed or distro-managed binary should keep its characteristics.
	mode := fs.FileMode(0o755)
	if info, statErr := os.Stat(target); statErr == nil {
		mode = info.Mode().Perm()
	}
	if err := replaceBinary(target, binary, mode); err != nil {
		return fmt.Errorf("replace executable: %w", err)
	}
	return nil
}

// extractBinary returns the bytes of the executable inside a GoReleaser
// .tar.gz release asset. Only the single expected member is read into memory;
// no other archive member is ever written to disk. Member types are checked
// before names so that, for example, a symlink named "golab" can never be
// mistaken for the executable; all names still pass the path allowlist.
func extractBinary(archive []byte, goos string, limit int64) ([]byte, error) {
	want := "golab"
	if goos == "windows" {
		want = "golab.exe"
	}
	if len(archive) == 0 {
		return nil, fmt.Errorf("%w: empty archive", ErrInvalidArchive)
	}
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("%w: open gzip stream: %w", ErrInvalidArchive, err)
	}
	defer zr.Close()

	// A gzip bomb can expand far beyond the compressed size. Bound the
	// decompressed stream itself, not just the declared tar member sizes.
	tr := tar.NewReader(&boundedReader{r: zr, limit: limit})
	var binary []byte
	matches := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: read tar entries: %w", ErrInvalidArchive, err)
		}
		// Member types are checked before names so a symlink named "golab"
		// can never be mistaken for the executable, and so special files
		// report their real failure (unexpected type) rather than merely an
		// unknown name.
		switch hdr.Typeflag {
		case tar.TypeDir, tar.TypeReg:
			// Only regular files may supply executable bytes; directories are
			// still path-checked below before being skipped.
		default:
			return nil, fmt.Errorf("%w: %q has type %d", ErrUnexpectedArchiveMember, hdr.Name, hdr.Typeflag)
		}
		if !safeArchivePath(hdr.Name) {
			return nil, fmt.Errorf("%w: %q", ErrUnsafeArchivePath, hdr.Name)
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		if hdr.Size > limit {
			return nil, fmt.Errorf("%w: member %q declares %d bytes", ErrTooLarge, hdr.Name, hdr.Size)
		}
		if hdr.Name != want {
			// Documentation members are skipped in memory, never extracted.
			if _, err := io.Copy(io.Discard, io.LimitReader(tr, hdr.Size)); err != nil {
				return nil, fmt.Errorf("%w: read tar member %q: %w", ErrInvalidArchive, hdr.Name, err)
			}
			continue
		}
		matches++
		if matches > 1 {
			return nil, fmt.Errorf("%w: %q", ErrDuplicateBinary, want)
		}
		data, err := io.ReadAll(io.LimitReader(tr, hdr.Size))
		if err != nil {
			return nil, fmt.Errorf("%w: read executable member: %w", ErrInvalidArchive, err)
		}
		if int64(len(data)) != hdr.Size {
			return nil, fmt.Errorf("%w: truncated executable member", ErrInvalidArchive)
		}
		binary = data
	}
	if matches == 0 {
		return nil, fmt.Errorf("%w: %q", ErrBinaryNotFound, want)
	}
	if len(binary) == 0 {
		return nil, fmt.Errorf("%w: %q", ErrEmptyBinary, want)
	}
	return binary, nil
}

// flatArchiveFiles is the complete set of root-level files our GoReleaser
// archives may contain: the golab binary, the four documentation files and
// one nested tar.gz holding the Agent Skills. Legacy golab-mcp names remain
// accepted (but never selected for extraction) so an older signed release
// stays installable during the transition; new releases do not ship them.
// The skill bundle is FLAT on
// purpose: v0.2.0 updaters reject every member containing "/", so a nested
// .agents/skills/... layout made signed self-update fail after v0.3.0.
// An exact allowlist (rather than "any flat name") keeps a hostile extra file
// from being accepted just because it has no slash.
var flatArchiveFiles = map[string]bool{
	"LICENSE":             true,
	"NOTICE":              true,
	"README.md":           true,
	"CHANGELOG.md":        true,
	"golab":               true,
	"golab.exe":           true,
	"golab-mcp":           true,
	"golab-mcp.exe":       true,
	"golab-skills.tar.gz": true,
}

// safeArchivePath accepts only the exact flat names above. This is identical
// to the v0.2.0 policy (empty/dot names, absolute paths, backslashes, ".."
// and any slash are rejected) with one added name: golab-skills.tar.gz.
// In particular nested skill paths are NOT accepted; the installers unpack
// the flat bundle themselves after verifying the outer archive.
func safeArchivePath(name string) bool {
	if name == "" || name == "." || name == ".." || path.IsAbs(name) {
		return false
	}
	// A backslash is a separator on Windows; never interpret one in an
	// archive member name. This also rejects the old "..\\evil" style.
	if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return false
	}
	return flatArchiveFiles[name]
}

// boundedReader fails once limit decompressed bytes have been read; it never
// silently truncates, so an overlong stream is reported as ErrTooLarge.
type boundedReader struct {
	r     io.Reader
	limit int64
	read  int64
}

func (b *boundedReader) Read(p []byte) (int, error) {
	if b.read >= b.limit {
		return 0, fmt.Errorf("%w: decompressed archive exceeds %d bytes", ErrTooLarge, b.limit)
	}
	if remaining := b.limit - b.read; int64(len(p)) > remaining {
		p = p[:remaining]
	}
	n, err := b.r.Read(p)
	b.read += int64(n)
	return n, err
}

// replaceBinary installs data at target. On Windows a running .exe cannot be
// overwritten, so it is renamed to .old first; the new binary takes its place
// and the .old file is removed on the next start by CleanupOld. The currently
// running executable is never deleted. On Unix an atomic rename over the target
// is sufficient and preserves the running process.
//
// The exclusive update lock (updateLockPath) is held for the whole swap, so a
// concurrent updater serialises behind this one and CleanupOld at another
// process's startup cannot delete the .old rollback backup mid-swap.
func replaceBinary(target string, data []byte, mode fs.FileMode) error {
	lock, err := acquireUpdateLock(target, replaceBinaryLockTimeout)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Unlock() }()

	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".golab-update-*")
	if err != nil {
		return fmt.Errorf("create update temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // no-op once the temp file has been renamed

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write update temp file: %w", err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod update temp file: %w", err)
	}
	if err := syncFile(tmp); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync update temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close update temp file: %w", err)
	}

	// Move the current executable aside on every platform, not just Windows:
	// a failed install can then be rolled back instead of leaving no binary.
	// CleanupOld removes the backup on the next start.
	backup := target + ".old"
	if _, statErr := os.Stat(target); statErr == nil {
		if err := os.Remove(backup); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove stale backup: %w", err)
		}
		if err := os.Rename(target, backup); err != nil {
			return fmt.Errorf("rename running executable to backup: %w", err)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("stat running executable: %w", statErr)
	}
	if err := os.Rename(tmpName, target); err != nil {
		installErr := err
		// Roll back so the installation is not left without an executable.
		if rbErr := os.Rename(backup, target); rbErr != nil {
			return fmt.Errorf("install new executable: %w; rollback also failed: %w; recover manually from %s", installErr, rbErr, backup)
		}
		return fmt.Errorf("install new executable: %w", installErr)
	}
	// Best-effort: persist the new directory entry after a successful rename.
	syncParentDir(dir)
	return nil
}

// syncParentDir fsyncs the directory holding a renamed executable so the
// directory entry itself reaches stable storage. It is best-effort: some
// platforms and filesystems reject Sync on a directory handle, and a failure
// here must not turn a completed install into an error.
func syncParentDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	defer d.Close()
	_ = syncFile(d)
}

// CleanupOld removes the .old backup left by a Windows self-update. The CLI
// composition root calls this at startup. It is idempotent and never removes
// the currently installed executable.
//
// It takes the same exclusive update lock as replaceBinary (symmetric with
// the swap, P3-5), so startup cleanup serialises against an in-flight
// update; if the lock cannot be taken within cleanupOldLockTimeout it
// refuses to delete anything rather than racing the swap unlocked. It also
// refuses to delete .old when the target itself is missing: a crash between
// the target->.old and temp->target renames leaves the only copy of the
// binary at .old, and deleting it (the old behaviour) would make recovery
// impossible. Preserving it is not a startup error — a human can rename it
// back, and a later startup with a present target will clean it up.
func CleanupOld(target string) error {
	lock, err := acquireUpdateLock(target, cleanupOldLockTimeout)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Unlock() }()

	if _, err := os.Stat(target); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	err = os.Remove(target + ".old")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
