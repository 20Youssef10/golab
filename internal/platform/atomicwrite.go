package platform

import (
	"os"
	"path/filepath"
	"runtime"
)

// WriteFileAtomic writes data to a temporary file in the same directory as
// path, fsyncs it, then atomically replaces path. On Windows the replace
// uses MoveFileEx with MOVEFILE_REPLACE_EXISTING so the destination is never
// pre-deleted (which would open a data-loss window on crash); on POSIX a
// plain rename replaces atomically. The parent directory is fsynced on a
// best-effort basis so the rename itself is durable.
//
// perm is applied to the temp file before the rename (ignored subject to
// ACLs on Windows, matching MakePrivate). A zero perm leaves os.CreateTemp's
// default 0600 in place, so callers that need another mode must pass it.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".golab-atomic-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if perm != 0 {
		if err := tmp.Chmod(perm); err != nil {
			_ = tmp.Close()
			return err
		}
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := replaceFile(tmpName, path); err != nil {
		return err
	}
	_ = SyncParentDir(dir)
	return nil
}

// ReplaceAtomic atomically replaces dst with the already-written tmp file.
// The caller must place tmp in the same directory/filesystem as dst: there
// is no cross-volume fallback. It never pre-deletes dst, so a crash cannot
// leave the destination missing. The parent directory is fsynced
// best-effort after the replace.
func ReplaceAtomic(tmp, dst string) error {
	if err := replaceFile(tmp, dst); err != nil {
		return err
	}
	_ = SyncParentDir(filepath.Dir(dst))
	return nil
}

// SyncParentDir best-effort fsyncs a directory so a rename into it is
// durable. Windows refuses directory fsync on some filesystems, so failures
// there are swallowed and this function returns nil; on other platforms it
// returns the fsync error. Most callers use it on a best-effort basis.
func SyncParentDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	if err := d.Sync(); err != nil && runtime.GOOS != "windows" {
		return err
	}
	return nil
}
