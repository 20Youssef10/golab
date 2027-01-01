package contents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/platform"
)

// This file ports upstream PR #267 (recursive upload/download) with the
// security checklist from that PR and AUDIT-02: reject untrusted remote entry
// names, verify canonical local containment, reject local symlinks, bound the
// recursion depth and keep remote paths in `path` / local paths in `filepath`.

// Mkdir creates a remote directory via a plain {"type":"directory"} model PUT.
func (c *client) Mkdir(ctx context.Context, remotePath string) error {
	clean, err := normalizeRemotePath(remotePath)
	if err != nil {
		return err
	}
	if clean == "" {
		return fmt.Errorf("%w: empty directory path", ErrUnsafePath)
	}
	body, err := json.Marshal(struct {
		Type string `json:"type"`
	}{Type: "directory"})
	if err != nil {
		return fmt.Errorf("contents: encode directory model: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, c.reqTimeout())
	defer cancel()
	resp, err := c.send(ctx, "mkdir", http.MethodPut, clean, nil, bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return &TransportError{Op: "mkdir", Err: err}
	}
	return nil
}

// ensuredDirs remembers remote directories already created successfully
// during one UploadDir, so a directory ensured as a parent fallback (or
// created by the walk) is never PUT again within the same upload. Only
// successes are remembered: a failed Mkdir keeps its current retry and
// recursion behaviour.
type ensuredDirs struct {
	mu  sync.Mutex
	set map[string]struct{}
}

func newEnsuredDirs() *ensuredDirs {
	return &ensuredDirs{set: make(map[string]struct{})}
}

func (e *ensuredDirs) has(p string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, ok := e.set[p]
	return ok
}

func (e *ensuredDirs) add(p string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.set[p] = struct{}{}
}

// mkdirOnce creates remotePath unless this upload already created it.
func (c *client) mkdirOnce(ctx context.Context, ensured *ensuredDirs, remotePath string) error {
	if ensured.has(remotePath) {
		return nil
	}
	if err := c.Mkdir(ctx, remotePath); err != nil {
		return err
	}
	ensured.add(remotePath)
	return nil
}

// ensureRemoteDir creates remotePath, creating missing parents on a 404 or
// 500. It deliberately stops at the "content" root and never recurses on a
// 4xx such as 403 (upstream test_upload_dir_does_not_recurse_on_403).
// Directories it creates are remembered in ensured so the walk does not
// repeat the same Mkdir PUT later in the same upload.
func (c *client) ensureRemoteDir(ctx context.Context, ensured *ensuredDirs, remotePath string) error {
	if ensured.has(remotePath) {
		return nil
	}
	err := c.mkdirOnce(ctx, ensured, remotePath)
	if err == nil {
		return nil
	}
	var se *StatusError
	retryable := errors.Is(err, ErrNotFound) ||
		(errors.As(err, &se) && se.Status == http.StatusInternalServerError)
	if !retryable {
		return err
	}
	parent := path.Dir(remotePath)
	if parent == "." || parent == remotePath || parent == "content" {
		return err
	}
	if err := c.ensureRemoteDir(ctx, ensured, parent); err != nil {
		return err
	}
	return c.mkdirOnce(ctx, ensured, remotePath)
}

// normalizeRemotePath strips outer slashes and normalises with POSIX `path`.
// Traversal out of the VM root is rejected; "." maps to the root (empty).
func normalizeRemotePath(remote string) (string, error) {
	cleaned := strings.TrimSpace(remote)
	cleaned = strings.Trim(cleaned, "/")
	if cleaned == "" {
		return "", nil
	}
	if strings.ContainsAny(cleaned, "\\\x00") {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, remote)
	}
	normalized := path.Clean(cleaned)
	if normalized == "." {
		return "", nil
	}
	if normalized == ".." || strings.HasPrefix(normalized, "../") {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, remote)
	}
	return normalized, nil
}

// validateEntryName rejects a remote directory entry whose *name* could
// escape the destination tree. The server-supplied `path` field is ignored.
func validateEntryName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		return fmt.Errorf("%w: %q", ErrUnsafePath, name)
	}
	return nil
}

// UploadDir walks localDir top-down without following symlinks and mirrors it
// under remoteDir. Empty directories are preserved; symlinked files and
// directories are skipped. A symlinked *root* is resolved first so uploading
// `~/link-to-project` does not silently upload zero files (the walk would
// otherwise Lstat the root, see a symlink, and skip it). It returns the number
// of files uploaded. UploadDir is UploadDirJobs with jobs=1: the exact
// sequential walk, wire order and error semantics.
func (c *client) UploadDir(ctx context.Context, localDir, remoteDir string) (int, error) {
	return c.UploadDirJobs(ctx, localDir, remoteDir, 1)
}

// UploadDirJobs is UploadDir with bounded-concurrency file uploads. With
// jobs <= 1 it is the sequential walk. With jobs > 1 the tree is first
// collected and every directory created sequentially (so parents exist
// before files reference them and directory PUTs stay deduplicated via
// ensuredDirs); files then upload through a worker pool over the client's
// single reused HTTP transport. The first failure cancels the derived
// context so no new file starts, in-flight uploads finish or fail fast,
// and that first error is returned with the count completed so far. All
// workers have exited before this returns (no goroutine leak).
func (c *client) UploadDirJobs(ctx context.Context, localDir, remoteDir string, jobs int) (int, error) {
	// Defensive ceiling: each worker holds an open file and an in-flight
	// request, so an unbounded jobs value would exhaust file descriptors.
	// The CLI validates the same range; library callers get clamped here.
	const maxUploadJobs = 32
	if jobs < 1 {
		jobs = 1
	}
	if jobs > maxUploadJobs {
		jobs = maxUploadJobs
	}
	// Resolve the root once. os.Stat follows the link, so the directory check
	// already passed; WalkDir uses Lstat and would skip the link itself.
	root, err := filepath.EvalSymlinks(localDir)
	if err != nil {
		return 0, fmt.Errorf("contents: resolve local directory: %w", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return 0, err
	}
	if !info.IsDir() {
		return 0, fmt.Errorf("%w: %s", ErrNotDirectory, localDir)
	}
	base, err := normalizeRemotePath(remoteDir)
	if err != nil {
		return 0, err
	}
	ensured := newEnsuredDirs()
	if base != "" {
		if err := c.ensureRemoteDir(ctx, ensured, base); err != nil {
			return 0, err
		}
	}
	if jobs <= 1 {
		return c.uploadDirSequential(ctx, root, base, ensured)
	}
	return c.uploadDirParallel(ctx, root, base, ensured, jobs)
}

// uploadEntry is one visited node of the local tree, in walk order.
type uploadEntry struct {
	local  string
	remote string
	dir    bool
}

// collectUploadEntries is the single WalkDir traversal shared by the
// sequential and parallel uploaders (BE-38: they previously duplicated it).
// Symlinked files are skipped and symlinked directories are not descended
// into. BE-30: the walk enforces MaxRecursionDepth — previously only
// DownloadDir did — so an over-deep tree fails with ErrMaxDepth before any
// over-deep entry is uploaded.
func collectUploadEntries(root, base string, maxDepth int) ([]uploadEntry, error) {
	var entries []uploadEntry
	visit := func(local string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, local)
		if err != nil {
			return err
		}
		remote := base
		if rel != "." {
			remote = path.Join(base, filepath.ToSlash(rel))
		}
		if rel == "." {
			if entry.IsDir() {
				return nil // the root itself is never an upload entry
			}
		} else if depth := strings.Count(rel, string(filepath.Separator)); depth > maxDepth {
			// Depth = number of directory levels below the root.
			return fmt.Errorf("%w: exceeded %d levels at %q", ErrMaxDepth, maxDepth, rel)
		}
		entries = append(entries, uploadEntry{local: local, remote: remote, dir: entry.IsDir()})
		return nil
	}
	err := filepath.WalkDir(root, visit)
	return entries, err
}

// uploadDirSequential is the original top-down walk: directory PUTs and
// file PUTs interleave in walk order, and the first error stops the walk.
func (c *client) uploadDirSequential(ctx context.Context, root, base string, ensured *ensuredDirs) (int, error) {
	maxDepth := c.maxDepth
	if maxDepth <= 0 {
		maxDepth = MaxRecursionDepth
	}
	entries, err := collectUploadEntries(root, base, maxDepth)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, e := range entries {
		if e.dir {
			if err := c.mkdirOnce(ctx, ensured, e.remote); err != nil {
				return count, err
			}
			continue
		}
		// The containment check and the file open live in uploadOne so the
		// filesystem operation is not performed on a WalkDir callback path.
		if err := c.uploadOne(ctx, root, e.local, e.remote); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

type uploadTask struct {
	local  string
	remote string
}

// uploadDirParallel collects the tree, creates directories sequentially,
// then uploads files through a bounded worker pool.
func (c *client) uploadDirParallel(ctx context.Context, root, base string, ensured *ensuredDirs, jobs int) (int, error) {
	maxDepth := c.maxDepth
	if maxDepth <= 0 {
		maxDepth = MaxRecursionDepth
	}
	entries, err := collectUploadEntries(root, base, maxDepth)
	if err != nil {
		return 0, err
	}
	var dirs []string
	var files []uploadTask
	for _, e := range entries {
		if e.dir {
			dirs = append(dirs, e.remote)
			continue
		}
		files = append(files, uploadTask{local: e.local, remote: e.remote})
	}
	for _, dir := range dirs {
		if err := c.mkdirOnce(ctx, ensured, dir); err != nil {
			return 0, err
		}
	}
	if len(files) == 0 {
		return 0, nil
	}
	if jobs > len(files) {
		jobs = len(files)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	tasks := make(chan uploadTask)
	var wg sync.WaitGroup
	var mu sync.Mutex
	count := 0
	var firstErr error
	recordErr := func(err error) {
		mu.Lock()
		if firstErr == nil {
			firstErr = err
			cancel()
		}
		mu.Unlock()
	}
	for w := 0; w < jobs; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for task := range tasks {
				if ctx.Err() != nil {
					continue
				}
				if err := c.uploadOne(ctx, root, task.local, task.remote); err != nil {
					recordErr(err)
					continue
				}
				mu.Lock()
				count++
				mu.Unlock()
			}
		}()
	}
feed:
	for _, task := range files {
		select {
		case tasks <- task:
		case <-ctx.Done():
			break feed
		}
	}
	close(tasks)
	wg.Wait()
	if firstErr != nil {
		return count, firstErr
	}
	return count, nil
}

// uploadOne verifies containment and streams a single file to the VM. It is
// deliberately outside the filepath.WalkDir callback: gosec G122 flags file
// operations on callback paths, which can be swapped between walk and open.
func (c *client) uploadOne(ctx context.Context, root, local, remote string) error {
	if err := assertSafeLocalChild(root, local); err != nil {
		return err
	}
	// BE-36: the walk Lstat'ed this path and skipped symlinks, but between
	// that check and the open the entry can be swapped for one. Open without
	// following a final-element symlink and type-check the descriptor, so
	// the file verified is the file uploaded.
	f, _, err := platform.OpenNoFollow(local)
	if err != nil {
		if errors.Is(err, platform.ErrNotRegular) {
			return fmt.Errorf("%w: %s is not a regular file", ErrUnsafePath, filepath.Base(local))
		}
		if errors.Is(err, syscall.ELOOP) {
			return fmt.Errorf("%w: %s is a symlink", ErrUnsafePath, filepath.Base(local))
		}
		return err
	}
	writeErr := c.WriteStream(ctx, remote, f, DefaultChunkSize)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

// DownloadDir mirrors a remote directory tree into localPath. When the remote
// target is a single file it downloads that file instead (into localPath, or
// into a directory named after the remote file when localPath is/[looks like] a
// directory). It returns the number of files written.
func (c *client) DownloadDir(ctx context.Context, remotePath, localPath string) (int, error) {
	return c.downloadDir(ctx, remotePath, localPath, 0)
}

func (c *client) downloadDir(ctx context.Context, remotePath, localPath string, depth int) (int, error) {
	maxDepth := c.maxDepth
	if maxDepth <= 0 {
		maxDepth = MaxRecursionDepth
	}
	if depth > maxDepth {
		return 0, fmt.Errorf("%w: exceeded %d levels at %q", ErrMaxDepth, maxDepth, logxRedactPath(remotePath))
	}
	clean, err := normalizeRemotePath(remotePath)
	if err != nil {
		return 0, err
	}
	if isLocalSymlink(localPath) {
		return 0, fmt.Errorf("%w: refusing to traverse %s", ErrSymlink, localPath)
	}
	// The timeout is scoped to this single send+decode. Children receive
	// the caller's ctx below, never this derived one, so each request in
	// the tree gets a fresh budget instead of inheriting every ancestor's
	// deadline (BUG-06: the old code passed the parent's timed context to
	// all descendants, failing whole trees part-way through).
	reqCtx, cancel := context.WithTimeout(ctx, c.reqTimeout())
	resp, err := c.send(reqCtx, "download", http.MethodGet, clean, url.Values{"content": {"1"}}, nil)
	if err != nil {
		cancel()
		return 0, err
	}
	// Stream decoded content into a temp file on the destination
	// filesystem (mirroring ReadStream) instead of retaining whole decoded
	// files in RAM. decodeModel's scanner streams the response body
	// without retaining the encoded payload (P3-7 completion; see the
	// memory note on decodeModel for the narrow non-string residuals).
	// A directory model ignores the writer and only carries entries; its
	// empty temp file is removed below.
	// BE-37: the destination temp file (and its parent directory) is created
	// lazily, on the first decoded byte. A directory model carries no
	// content, so a directory entry no longer leaves an empty temp file and
	// a stray parent directory behind before being recognised.
	parent := filepath.Dir(localPath)
	dst := &lazyTempFile{parent: parent, pattern: ".golab-recursive-*"}
	m, decErr := decodeModel(resp.Body, dst)
	_ = resp.Body.Close()
	cancel()
	if decErr != nil {
		dst.discard()
		return 0, fmt.Errorf("contents: decode %s: %w", logxRedactPath(clean), decErr)
	}
	if m.Type != "directory" {
		tmp, tmpName, err := dst.materialize()
		if err != nil {
			return 0, err
		}
		return c.downloadSingleFromTemp(clean, localPath, m, tmp, tmpName)
	}
	dst.discard()
	if err := os.MkdirAll(localPath, 0o700); err != nil {
		return 0, err
	}
	realRoot, err := filepath.EvalSymlinks(localPath)
	if err != nil {
		return 0, fmt.Errorf("contents: resolve local directory: %w", err)
	}
	count := 0
	for _, entry := range m.Entries {
		if err := validateEntryName(entry.Name); err != nil {
			return count, err
		}
		childRemote := path.Join(clean, entry.Name)
		childLocal := filepath.Join(localPath, entry.Name)
		if err := assertSafeLocalChild(realRoot, childLocal); err != nil {
			return count, err
		}
		n, err := c.downloadDir(ctx, childRemote, childLocal, depth+1)
		count += n
		if err != nil {
			return count, err
		}
	}
	return count, nil
}

// downloadSingleFromTemp finishes a streamed single-file download: the
// content already sits in tmp (written by decodeModel), so this only
// resolves the destination (including the directory-target rules),
// verifies presence and containment, then atomically renames the temp
// file into place. It owns tmp and tmpName.
func (c *client) downloadSingleFromTemp(remotePath, localPath string, m *Model, tmp *os.File, tmpName string) (int, error) {
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}()
	if isLocalSymlink(localPath) {
		return 0, fmt.Errorf("%w: refusing to overwrite %s", ErrSymlink, localPath)
	}
	if !m.ContentPresent() {
		return 0, fmt.Errorf("%w: %s", ErrMissingContent, logxRedactPath(remotePath))
	}
	dirTarget := strings.HasSuffix(localPath, "/") || strings.HasSuffix(localPath, string(filepath.Separator))
	if !dirTarget {
		if info, err := os.Stat(localPath); err == nil && info.IsDir() {
			dirTarget = true
		}
	}
	target := localPath
	if dirTarget {
		name := m.Name
		if name == "" {
			name = path.Base(remotePath)
		}
		if err := validateEntryName(name); err != nil {
			return 0, err
		}
		if err := os.MkdirAll(localPath, 0o700); err != nil {
			return 0, err
		}
		target = filepath.Join(localPath, name)
		root, err := filepath.EvalSymlinks(localPath)
		if err != nil {
			return 0, fmt.Errorf("contents: resolve local directory: %w", err)
		}
		if err := assertSafeLocalChild(root, target); err != nil {
			return 0, err
		}
	} else if err := os.MkdirAll(filepath.Dir(localPath), 0o700); err != nil {
		return 0, err
	}
	// The temp file already holds the streamed content on the destination
	// filesystem; make it private, durable, then rename it into place so
	// readers never observe a partial file.
	if err := tmp.Chmod(0o600); err != nil {
		return 0, err
	}
	if err := tmp.Sync(); err != nil {
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	if err := platform.ReplaceAtomic(tmpName, target); err != nil {
		return 0, err
	}
	return 1, nil
}

// isLocalSymlink also strips trailing separators, so a symlinked directory
// passed as "link/" is still recognised and refused.
func isLocalSymlink(p string) bool {
	if p == "" {
		return false
	}
	stripped := strings.TrimRight(p, "/\\")
	if stripped == "" {
		stripped = p
	}
	info, err := os.Lstat(stripped)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// assertSafeLocalChild rejects symlinks and any child whose canonical path
// escapes realRoot. `filepath.Rel` is used instead of string prefix matching so
// Windows drive letters and casing cannot be confused.
func assertSafeLocalChild(realRoot, childLocal string) error {
	if isLocalSymlink(childLocal) {
		return fmt.Errorf("%w: refusing to overwrite %s", ErrSymlink, childLocal)
	}
	parent := filepath.Dir(childLocal)
	realParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrUnsafePath, childLocal, err)
	}
	realChild := filepath.Join(realParent, filepath.Base(childLocal))
	if realChild == realRoot {
		return fmt.Errorf("%w: %s", ErrUnsafePath, childLocal)
	}
	rel, err := filepath.Rel(realRoot, realChild)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: %s", ErrUnsafePath, childLocal)
	}
	return nil
}

func logxRedactPath(p string) string {
	// Remote paths never carry the token (it is a query parameter), but keep
	// defensive redaction of free-form values on error paths.
	return logx.Redact(p)
}

// lazyTempFile defers creating a temp file until the first write (BE-37).
// Before the first byte it costs nothing on disk; discard removes a created
// file and is a no-op otherwise.
type lazyTempFile struct {
	parent  string
	pattern string
	f       *os.File
	name    string
}

func (l *lazyTempFile) Write(p []byte) (int, error) {
	if l.f == nil {
		if _, _, err := l.materialize(); err != nil {
			return 0, err
		}
	}
	return l.f.Write(p)
}

// materialize guarantees the file exists and returns it with its name.
func (l *lazyTempFile) materialize() (*os.File, string, error) {
	if l.f != nil {
		return l.f, l.name, nil
	}
	if err := os.MkdirAll(l.parent, 0o700); err != nil {
		return nil, "", err
	}
	f, err := os.CreateTemp(l.parent, l.pattern)
	if err != nil {
		return nil, "", err
	}
	l.f, l.name = f, f.Name()
	return l.f, l.name, nil
}

func (l *lazyTempFile) discard() {
	if l.f == nil {
		return
	}
	_ = l.f.Close()
	_ = os.Remove(l.name)
	l.f, l.name = nil, ""
}
