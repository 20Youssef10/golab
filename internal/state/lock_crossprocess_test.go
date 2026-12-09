package state

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

// P3-9 (docs/audit/2026-12-09-accounts-ssh/01-accounts-management-review.md):
// the session/settings flocks existed, but contention was only ever proven
// single-process (separate store instances in one process, e.g.
// TestSettingsUpdateConcurrentStoresKeepAllFields; internal/auth's
// TestFileStoreSaveHonoursCrossProcessLock and internal/update's
// TestReplaceBinarySerialisesOnUpdateLock hold an external flock in the
// test process itself). This test holds sessions.json.lock in a real child
// process so the proof covers the actual two-process case: a peer CLI
// invocation holding the lock must block this process's Put, make a
// short-deadline locked() call fail with the lock-timeout error, and let
// the blocked Put land once released.
//
// The child is this test binary re-exec'd against the sentinel helper test
// below (the mcpserver fake-golab / sshx proxy-helper re-exec pattern,
// adapted to a sentinel test because package state has no TestMain). The
// gofrs/flock library provides the cross-process semantics on every
// platform including Windows (LockFileEx), and re-exec'ing the test binary
// is already proven on Windows CI by the mcpserver harness, so — unlike a
// unix-only mechanism — this test needs no build tag and runs everywhere.

const (
	stateLockHelperEnv  = "GOLAB_TEST_STATE_LOCK_HELPER"
	stateLockPathEnv    = "GOLAB_TEST_STATE_LOCK_PATH"
	stateLockReadyEnv   = "GOLAB_TEST_STATE_LOCK_READY"
	stateLockReleaseEnv = "GOLAB_TEST_STATE_LOCK_RELEASE"
)

// TestStateLockHolderHelper is the child-process half of
// TestStoreLockContendedByOtherProcess: it acquires the flock named by the
// environment, signals readiness through a file, holds the lock until the
// release file appears, then unlocks and exits. In a normal suite run (env
// absent) it skips immediately.
func TestStateLockHolderHelper(t *testing.T) {
	if os.Getenv(stateLockHelperEnv) != "1" {
		t.Skip("state lock-holder helper: only runs re-exec'd by TestStoreLockContendedByOtherProcess")
	}
	lockPath := os.Getenv(stateLockPathEnv)
	readyPath := os.Getenv(stateLockReadyEnv)
	releasePath := os.Getenv(stateLockReleaseEnv)
	if lockPath == "" || readyPath == "" || releasePath == "" {
		t.Fatal("state lock-holder helper: lock/ready/release path env missing")
	}
	lock := flock.New(lockPath)
	if err := lock.Lock(); err != nil {
		t.Fatalf("state lock-holder helper: lock: %v", err)
	}
	defer func() { _ = lock.Unlock() }()
	if err := os.WriteFile(readyPath, []byte("locked\n"), 0o600); err != nil {
		t.Fatalf("state lock-holder helper: ready signal: %v", err)
	}
	deadline := time.Now().Add(25 * time.Second)
	for {
		if _, err := os.Stat(releasePath); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("state lock-holder helper: release never signalled")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestStoreLockContendedByOtherProcess proves Store.Put honours a flock
// held by another process: while the child holds sessions.json.lock a
// short-deadline locked() call times out without running its callback and
// a public Put (fixed 10s internal budget) stays blocked without writing;
// after the child releases, the Put completes and its session lands.
func TestStoreLockContendedByOtherProcess(t *testing.T) {
	dir := t.TempDir()
	sessionsPath := filepath.Join(dir, "sessions.json")
	store, err := NewStore(sessionsPath)
	if err != nil {
		t.Fatal(err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("lock-holder executable: %v", err)
	}
	readyPath := filepath.Join(dir, "holder-ready")
	releasePath := filepath.Join(dir, "holder-release")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestStateLockHolderHelper$", "-test.count=1")
	cmd.Env = append(os.Environ(),
		stateLockHelperEnv+"=1",
		stateLockPathEnv+"="+sessionsPath+".lock",
		stateLockReadyEnv+"="+readyPath,
		stateLockReleaseEnv+"="+releasePath,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start lock-holder process: %v", err)
	}
	// Buffered so the waiter goroutine can always send and exit, including
	// on a Fatalf path; stopChild (deferred) always receives it, so no
	// goroutine or child process outlives the test.
	childDone := make(chan error, 1)
	go func() { childDone <- cmd.Wait() }()
	stopped := false
	stopChild := func() {
		if stopped {
			return
		}
		stopped = true
		_ = os.WriteFile(releasePath, []byte("release\n"), 0o600)
		select {
		case <-childDone:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-childDone
		}
	}
	defer stopChild()

	// Gate on the child's ready signal (condition-paced polling with a
	// generous deadline), never a fixed sleep hoping the child started.
	readyDeadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(readyPath); err == nil {
			break
		}
		if time.Now().After(readyDeadline) {
			stopChild()
			t.Fatalf("lock-holder process never signalled readiness (stdout=%q stderr=%q)", stdout.String(), stderr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Timeout arm: the same locked() path the public API uses, with a short
	// context instead of Put/List's fixed 10s, so the suite stays fast on
	// every CI platform while exercising identical semantics. The callback
	// must not run and the error must name the lock while still wrapping
	// context.DeadlineExceeded.
	fnRan := false
	lockCtx, lockCancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	err = store.locked(lockCtx, func() error { fnRan = true; return nil })
	lockCancel()
	if fnRan {
		t.Fatal("locked callback ran while another process held the lock")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("locked under cross-process contention: %v; want wrapped context.DeadlineExceeded", err)
	}
	if !strings.Contains(err.Error(), "timed out acquiring state lock") {
		t.Fatalf("locked under cross-process contention: %v; want the lock-timeout message", err)
	}

	// Blocking arm: a public Put stays blocked (well inside its own 10s
	// budget) and writes nothing while the child holds the lock.
	done := make(chan error, 1)
	go func() { done <- store.Put(Session{Name: "lockpeer"}) }()
	select {
	case err := <-done:
		t.Fatalf("Put completed while another process held the lock: %v", err)
	case <-time.After(300 * time.Millisecond):
		// Expected: Put is waiting for the cross-process lock.
	}
	if _, err := os.Stat(sessionsPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sessions file appeared while the lock was held (stat err = %v)", err)
	}

	// Release: the child unlocks and exits, and the blocked Put lands.
	stopChild()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Put after lock release: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Put did not complete after the lock was released")
	}

	all, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := all["lockpeer"]; !ok {
		t.Fatalf("contending Put did not land after release: %v", all)
	}
}
