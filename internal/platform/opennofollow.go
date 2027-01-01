package platform

import (
	"errors"
	"io"
	"os"
)

// ErrNotRegular is returned by OpenNoFollow when the opened path is not a
// regular file (directory, FIFO, device, socket). Symlinks are refused by
// the open itself and surface as the operating system's ELOOP error.
var ErrNotRegular = errors.New("not a regular file")

// OpenNoFollow opens a regular file for reading without following a symlink
// at the final path element (O_NOFOLLOW on Unix). It closes the Lstat→open
// window that a path-based check leaves: a symlink planted between the check
// and the open is refused by the kernel, and the descriptor's own Stat
// confirms the opened object is a regular file — so the identity that was
// verified is the identity that was opened, not whatever the path names by
// the time the read happens. The caller owns the returned file.
//
// Directory components are not resolved with O_NOFOLLOW: the helper guards
// the credential file itself, which is the element an attacker swaps.
func OpenNoFollow(path string) (*os.File, os.FileInfo, error) {
	return openNoFollowImpl(path)
}

// ErrChangedDuringRead is returned by ReadPrivateFile when the path no longer
// names the regular file that was opened, i.e. it was replaced while being
// read.
var ErrChangedDuringRead = errors.New("changed during read")

// ReadPrivateFile reads a credential/state file with the full private-file
// refusal: opened without following a symlink (OpenNoFollow), type-checked on
// the descriptor, read whole, and then re-checked so the path still names the
// same inode afterwards. It is the shared implementation behind the token,
// account-registry and host-key stores (BE-12: four packages used to carry
// their own Lstat/ReadFile/Lstat/SameFile copy). Callers map the errors to
// their own sentinels: os.ErrNotExist when absent, ErrNotRegular for a
// non-regular file, ELOOP for a symlink, ErrChangedDuringRead for a swap.
func ReadPrivateFile(path string) ([]byte, os.FileInfo, error) {
	f, info, err := OpenNoFollow(path)
	if err != nil {
		return nil, nil, err
	}
	data, readErr := io.ReadAll(f)
	closeErr := f.Close()
	if readErr != nil {
		return nil, nil, readErr
	}
	if closeErr != nil {
		return nil, nil, closeErr
	}
	after, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !after.Mode().IsRegular() || !os.SameFile(info, after) {
		return nil, nil, ErrChangedDuringRead
	}
	return data, info, nil
}
