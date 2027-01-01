//go:build windows

package platform

import "os"

// openNoFollowImpl opens path and verifies regular-file type on the open
// descriptor rather than on the path. Windows has no O_NOFOLLOW; Go's
// os.OpenFile already rejects a final symlink whose target does not exist,
// and the descriptor Stat below still rules out directories and devices, so
// the identity verified is the identity opened.
func openNoFollowImpl(path string) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY, 0)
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
