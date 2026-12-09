//go:build !windows

package platform

import "os"

// makePrivateImpl restricts a file to owner-only access (0600).
func makePrivateImpl(p string) error {
	return os.Chmod(p, 0o600)
}
