//go:build windows

package platform

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// F-06: MakePrivate on Windows must replace the DACL with a single
// owner-only ACE. Asserted on the windows CI runners (cross-compilation
// cannot execute ACLs); the unix 0600 behaviour stays covered by
// TestMakePrivate in platform_test.go.
func TestMakePrivateWindowsOwnerOnlyDACL(t *testing.T) {
	p := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := MakePrivate(p); err != nil {
		t.Fatal(err)
	}

	sd, err := windows.GetNamedSecurityInfo(p, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if sd == nil {
		t.Fatal("no security descriptor after MakePrivate")
	}
	owner, _, err := sd.Owner()
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if dacl == nil {
		t.Fatal("no DACL after MakePrivate")
	}
	if dacl.AceCount != 1 {
		t.Fatalf("DACL AceCount = %d, want exactly 1 (owner only)", dacl.AceCount)
	}
	var entry *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(dacl, 0, &entry); err != nil {
		t.Fatal(err)
	}
	if entry.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
		t.Fatalf("ACE type = %d, want ACCESS_ALLOWED %d", entry.Header.AceType, windows.ACCESS_ALLOWED_ACE_TYPE)
	}
	entrySID := (*windows.SID)(unsafe.Pointer(&entry.SidStart))
	if !owner.Equals(entrySID) {
		t.Fatalf("ACE SID = %s, want owner %s", entrySID.String(), owner.String())
	}
	if entry.Mask&windows.FILE_READ_DATA == 0 || entry.Mask&windows.FILE_WRITE_DATA == 0 {
		t.Fatalf("owner ACE mask = %#x, want read+write rights", uint32(entry.Mask))
	}

	// Idempotent: a second call keeps exactly the one owner ACE.
	if err := MakePrivate(p); err != nil {
		t.Fatal(err)
	}
	sd, err = windows.GetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err = sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if dacl.AceCount != 1 {
		t.Fatalf("after second MakePrivate: AceCount = %d, want 1", dacl.AceCount)
	}
}
