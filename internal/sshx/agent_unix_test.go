//go:build !windows

package sshx

import (
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh/agent"
)

// startFakeAgentListener serves handle on every accepted Unix-socket
// connection and returns the socket path plus an accept counter. Accepted
// connections are tracked so cleanup can force handler goroutines out.
func startFakeAgentListener(t *testing.T, handle func(net.Conn)) (string, *atomic.Int32) {
	t.Helper()
	// Short socket dir: t.TempDir() paths exceed the 104-byte sun_path
	// limit on macOS once the long test name is included (bind EINVAL).
	dir, err := os.MkdirTemp("", "gsa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	var accepts atomic.Int32
	var mu sync.Mutex
	var conns []net.Conn
	stopped := false
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepts.Add(1)
			mu.Lock()
			if stopped {
				mu.Unlock()
				_ = conn.Close()
				continue
			}
			conns = append(conns, conn)
			mu.Unlock()
			go handle(conn)
		}
	}()
	t.Cleanup(func() {
		mu.Lock()
		stopped = true
		snapshot := conns
		conns = nil
		mu.Unlock()
		_ = ln.Close()
		for _, c := range snapshot {
			_ = c.Close()
		}
	})
	return path, &accepts
}

// resetAgentCacheForTest isolates the process-lifetime agent cache: it
// clears any cached connection, shortens the list-bound seam, disables
// the signer hook, and restores everything (closing the cache again) at
// cleanup so no test leaks a dialled agent connection into another.
func resetAgentCacheForTest(t *testing.T) {
	t.Helper()
	CloseAgentSigners()
	oldHook := agentSignersHook
	agentSignersHook = nil
	oldTimeout := agentSignersTimeout
	agentSignersTimeout = 150 * time.Millisecond
	t.Setenv("COLAB_TEST_AGENT", "")
	t.Cleanup(func() {
		CloseAgentSigners()
		agentSignersHook = oldHook
		agentSignersTimeout = oldTimeout
	})
}

// E3/P3-2: a fake agent that accepts the connection and never replies
// must make resolution return promptly (bounded by the list deadline),
// not hang. After CloseAgentSigners the next resolution re-dials.
func TestAgentSignersNeverReplyIsBounded(t *testing.T) {
	sock, accepts := startFakeAgentListener(t, func(conn net.Conn) {
		// Accept and hold the connection open without ever replying;
		// discard whatever the client pipeline sends.
		buf := make([]byte, 4096)
		for {
			if _, err := conn.Read(buf); err != nil {
				return
			}
		}
	})
	t.Setenv("SSH_AUTH_SOCK", sock)
	resetAgentCacheForTest(t)

	start := time.Now()
	if signers := agentSigners(); len(signers) != 0 {
		t.Fatalf("never-reply agent signers = %v; want none", signers)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("agentSigners took %v against a never-reply agent; want bounded by the list timeout", elapsed)
	}
	if got := accepts.Load(); got != 1 {
		t.Fatalf("accepts = %d; want 1 dial", got)
	}

	// Close-then-resolve re-dials (dial counter).
	CloseAgentSigners()
	if signers := agentSigners(); len(signers) != 0 {
		t.Fatalf("second never-reply signers = %v; want none", signers)
	}
	if got := accepts.Load(); got != 2 {
		t.Fatalf("accepts after close+resolve = %d; want 2 dials", got)
	}
}

// E3: with a working fake agent (a real x/crypto keyring served over the
// socket), the first resolution dials and caches, a second resolution
// reuses the cache without re-dialling, and CloseAgentSigners releases
// the connection so the next resolution re-dials and succeeds again.
func TestAgentSignersCloseThenResolveRedials(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyring := agent.NewKeyring()
	if err := keyring.Add(agent.AddedKey{PrivateKey: priv}); err != nil {
		t.Fatal(err)
	}
	sock, accepts := startFakeAgentListener(t, func(conn net.Conn) {
		_ = agent.ServeAgent(keyring, conn)
	})
	t.Setenv("SSH_AUTH_SOCK", sock)
	resetAgentCacheForTest(t)

	signers := agentSigners()
	if len(signers) != 1 {
		t.Fatalf("working agent signers = %d; want 1", len(signers))
	}
	if got := accepts.Load(); got != 1 {
		t.Fatalf("accepts = %d; want 1 dial", got)
	}
	// Cached: a second ask does not re-dial.
	if again := agentSigners(); len(again) != 1 {
		t.Fatalf("cached signers = %d; want 1", len(again))
	}
	if got := accepts.Load(); got != 1 {
		t.Fatalf("accepts after cached call = %d; want still 1 dial", got)
	}

	CloseAgentSigners()
	if again := agentSigners(); len(again) != 1 {
		t.Fatalf("signers after close+resolve = %d; want 1 (re-dialled)", len(again))
	}
	if got := accepts.Load(); got != 2 {
		t.Fatalf("accepts after close+resolve = %d; want 2 dials", got)
	}
}

// P3-7 regression: agentSigners hands out a COPY of the cached slice.
// Mutating the returned slice (here: nil-ing its element) must not affect
// the cache — a second call still returns the original signer. (Element
// values still share the agent connection; concurrent close remains the
// caller's contract, documented on CloseAgentSigners.)
func TestAgentSignersReturnsCopyOfCache(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyring := agent.NewKeyring()
	if err := keyring.Add(agent.AddedKey{PrivateKey: priv}); err != nil {
		t.Fatal(err)
	}
	sock, _ := startFakeAgentListener(t, func(conn net.Conn) {
		_ = agent.ServeAgent(keyring, conn)
	})
	t.Setenv("SSH_AUTH_SOCK", sock)
	resetAgentCacheForTest(t)

	signers := agentSigners()
	if len(signers) != 1 {
		t.Fatalf("agent signers = %d; want 1", len(signers))
	}
	want := signers[0]
	signers[0] = nil // caller-side mutation must not reach the cache

	again := agentSigners()
	if len(again) != 1 {
		t.Fatalf("cached signers after caller mutation = %d; want 1", len(again))
	}
	if again[0] == nil || again[0] != want {
		t.Fatalf("cache corrupted by caller mutation: got %v, want the original signer", again[0])
	}
	if &again[0] == &signers[0] {
		t.Fatal("agentSigners returned the cache backing array; want a copy")
	}
}
