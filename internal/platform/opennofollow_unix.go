//go:build !windows

package platform

import (
	"os"
	"syscall"
)

// openNoFollowImpl opens path with O_NOFOLLOW so a symlink at the final
// element is refused by the kernel (ELOOP) instead of being followed, and
// verifies regular-file type on the open descriptor rather than on the path.
//
// O_NONBLOCK is required for safety, not for I/O: opening a FIFO read-only
// blocks until a writer appears, so without it a planted FIFO would hang the
// process before the type check could run. With it the open returns at once,
// f.Stat reports a non-regular file and the descriptor is closed unread.
// O_NONBLOCK has no effect on regular files. O_CLOEXEC keeps the credential
// descriptor out of any child process.
func openNoFollowImpl(path string) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, ErrNotRegular
	}
	return f, info, nil
}
