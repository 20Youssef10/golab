//go:build windows

package platform

import "golang.org/x/sys/windows"

// replaceFile atomically replaces dst with src using MoveFileEx with
// MOVEFILE_REPLACE_EXISTING (plus WRITE_THROUGH for durability). The
// destination is never pre-deleted, so there is no window in which it is
// missing if the process crashes mid-replace. golang.org/x/sys is already a
// direct dependency (see go.mod), so no new dependency is introduced.
func replaceFile(src, dst string) error {
	from, err := windows.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}
