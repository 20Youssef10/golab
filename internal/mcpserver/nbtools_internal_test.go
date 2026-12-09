package mcpserver

import (
	"path/filepath"
	"testing"
	"time"
)

// nbPathLockRegistered reports whether the registry still holds an entry
// for p, inspecting the map under the registry mutex (same-package test).
func nbPathLockRegistered(p string) bool {
	key := p
	if abs, err := filepath.Abs(p); err == nil {
		key = abs
	}
	nbPathLocks.Lock()
	defer nbPathLocks.Unlock()
	_, ok := nbPathLocks.m[key]
	return ok
}

// B-11: a refcounted nbPathLocks entry is removed when the last (only)
// user unlocks, so the registry does not grow with every path ever locked.
func TestLockNotebookPathEntryRemovedAfterUnlock(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cells.ipynb")

	unlock := lockNotebookPath(p)
	if !nbPathLockRegistered(p) {
		t.Fatal("entry missing while path is locked")
	}
	unlock()
	if nbPathLockRegistered(p) {
		t.Fatal("entry still registered after last unlock")
	}
}

// B-11: same-path callers still serialise under the refcounted registry
// (a waiter keeps the entry alive), different paths still run in
// parallel, and the entry is removed only after the waiter unlocks.
func TestLockNotebookPathSamePathSerialises(t *testing.T) {
	dir := t.TempDir()
	p1 := filepath.Join(dir, "a.ipynb")
	p2 := filepath.Join(dir, "b.ipynb")

	unlock1 := lockNotebookPath(p1)

	// Same path: a second caller must block while the first holds.
	waiterAcquired := make(chan func(), 1)
	go func() { waiterAcquired <- lockNotebookPath(p1) }()
	select {
	case unlock := <-waiterAcquired:
		unlock()
		t.Fatal("second same-path lock acquired while first lock was held")
	case <-time.After(100 * time.Millisecond):
	}

	// Different path: must acquire promptly despite p1 being held.
	otherAcquired := make(chan func(), 1)
	go func() { otherAcquired <- lockNotebookPath(p2) }()
	select {
	case unlockOther := <-otherAcquired:
		unlockOther()
	case <-time.After(2 * time.Second):
		t.Fatal("different-path lock blocked behind same-path lock")
	}
	if nbPathLockRegistered(p2) {
		t.Fatal("different-path entry still registered after its unlock")
	}
	if !nbPathLockRegistered(p1) {
		t.Fatal("same-path entry removed while holder and waiter still counted")
	}

	// Releasing the holder must let the waiter in (serialisation, not
	// deadlock), and the entry must survive while the waiter holds.
	unlock1()
	var unlock2 func()
	select {
	case unlock2 = <-waiterAcquired:
	case <-time.After(2 * time.Second):
		t.Fatal("waiting same-path caller never acquired after holder unlocked")
	}
	if !nbPathLockRegistered(p1) {
		t.Fatal("entry removed while waiter held the lock")
	}
	unlock2()
	if nbPathLockRegistered(p1) {
		t.Fatal("entry still registered after waiter unlocked")
	}
}
