//go:build windows

package platform

import (
	"fmt"
	"runtime"

	"golang.org/x/sys/windows"
)

// makePrivateWindows restricts p to its owner by replacing the DACL with a
// protected DACL containing a single GENERIC_ALL allow ACE for the file's
// owner SID (F-06: MakePrivate was previously a no-op on Windows, leaving
// the 0600 invariant to whatever the %APPDATA% profile ACL happened to be).
// PROTECTED_DACL_SECURITY_INFORMATION additionally blocks inherited ACEs
// from the parent directory, so the result is exactly one ACE.
//
// API signatures verified against golang.org/x/sys v0.50.0 module source
// (windows/security_windows.go: GetNamedSecurityInfo, ACLFromEntries,
// (*SECURITY_DESCRIPTOR).Owner; windows/zsyscall_windows.go:
// SetNamedSecurityInfo, GetAce; constants SE_FILE_OBJECT,
// OWNER_SECURITY_INFORMATION, DACL_SECURITY_INFORMATION,
// PROTECTED_DACL_SECURITY_INFORMATION, GENERIC_ALL, GRANT_ACCESS,
// TRUSTEE_IS_SID) and the recipe mirrors x/sys's own
// TestGetACEsFromACL / TestBuildSecurityDescriptor. x/sys is already a
// direct dependency (see atomicwrite_windows.go).
//
// Any failure returns an error: callers must never believe the file is
// private when it is not.
func makePrivateWindows(p string) error {
	sd, err := windows.GetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("platform: read owner of %s: %w", p, err)
	}
	if sd == nil {
		return fmt.Errorf("platform: no security descriptor for %s", p)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return fmt.Errorf("platform: read owner SID of %s: %w", p, err)
	}
	if owner == nil {
		return fmt.Errorf("platform: no owner SID for %s", p)
	}

	// TrusteeValueFromSID requires the SID to be pinned for the call.
	var pinner runtime.Pinner
	defer pinner.Unpin()
	pinner.Pin(owner)

	// TrusteeType is left TRUSTEE_IS_UNKNOWN: the owner entry only needs
	// the SID (x/sys's TestGetACEsFromACL does the same for its owner
	// entry), and a file's owner is not invariably a plain user SID.
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_ALL,
		AccessMode:        windows.GRANT_ACCESS,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeValue: windows.TrusteeValueFromSID(owner),
		},
	}}, nil)
	if err != nil {
		return fmt.Errorf("platform: build owner-only ACL for %s: %w", p, err)
	}

	if err := windows.SetNamedSecurityInfo(p, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, acl, nil); err != nil {
		return fmt.Errorf("platform: set owner-only ACL on %s: %w", p, err)
	}
	return nil
}
