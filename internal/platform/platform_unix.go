//go:build !windows

package platform

import "os"

// makePrivateUnix restricts a file to owner-only access (0600).
func makePrivateUnix(p string) error {
	return os.Chmod(p, 0o600)
}
