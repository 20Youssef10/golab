//go:build !windows

package platform

import "os"

// replaceFile atomically replaces dst with src. POSIX rename overwrites an
// existing destination atomically.
func replaceFile(src, dst string) error {
	return os.Rename(src, dst)
}
