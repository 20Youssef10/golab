package sshx

// AUDIT-05 regression tests for the v0.6.0 wave: F-05/BUG-09/DRIFT-07 and the
// sshx P2 details (ResolveKey warning destination, WSURL escaping, ~/ expansion
// in the identity error path, context cancellation inside session.Run).

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/testutil/fakesshd"
)

// writeEncryptedKeyFile writes a passphrase-protected OpenSSH ed25519 key.
func writeEncryptedKeyFile(t *testing.T, path, passphrase string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "test", []byte(passphrase))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
}

// BUG-09: an encrypted default key with no agent must not be returned with an
// empty signer list. Non-TTY discovery continues to the next default key.
func TestResolveKeyEncryptedDefaultContinuesDiscovery(t *testing.T) {
	t.Setenv("COLAB_TEST_AGENT", "0")
	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeEncryptedKeyFile(t, filepath.Join(sshDir, "id_ed25519"), "pw12345")
	if err := generateEd25519PrivateKeyFile(filepath.Join(sshDir, "id_ecdsa")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	var warn bytes.Buffer
	got, err := ResolveKeyWithWriter("", &warn)
	if err != nil {
		t.Fatalf("ResolveKeyWithWriter: %v", err)
	}
	if got.Source != "id_ecdsa" {
		t.Fatalf("source = %q; want id_ecdsa (encrypted id_ed25519 skipped)", got.Source)
	}
	if len(got.Signers) != 1 {
		t.Fatalf("signers = %d; want 1 usable signer", len(got.Signers))
	}
}

// P2: Runner must route ResolveKey warnings to the configured Stderr, never to
// os.Stderr directly.
func TestRunnerResolveKeyWarningUsesConfiguredStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode-bit warning is Unix-only")
	}
	t.Setenv("COLAB_TEST_AGENT", "0")
	loose := filepath.Join(t.TempDir(), "id_loose")
	if err := generateEd25519PrivateKeyFile(loose); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o644); err != nil {
		t.Fatal(err)
	}
	var errBuf bytes.Buffer
	r := newRunner(t, Config{
		ProxyURL: "http://127.0.0.1:1", Token: logx.NewSecret("TOK"), Mode: ModeProxy,
		Identity: loose, Stdin: strings.NewReader(""), Stdout: &bytes.Buffer{},
		Stderr: &errBuf,
	})
	_, _ = r.Run(context.Background()) // dial to a dead port fails; warning is the point
	if !strings.Contains(errBuf.String(), "chmod 600") {
		t.Fatalf("configured stderr = %q; want loose-key warning routed there", errBuf.String())
	}
}

// P2: BuildWSURL must query-escape token and agent values so reserved
// characters cannot split or corrupt query parameters.
func TestBuildWSURLEscapesQueryParams(t *testing.T) {
	const tokenValue = "tok a+b&c=d"
	const agentValue = "agent x&y"
	got := BuildWSURL("https://host.example", logx.NewSecret(tokenValue), ModeCmd, agentValue)
	u, err := url.Parse(got)
	if err != nil {
		t.Fatalf("Parse(%q): %v", got, err)
	}
	if v := u.Query().Get("colab-runtime-proxy-token"); v != tokenValue {
		t.Fatalf("token param = %q; want %q (url %q)", v, tokenValue, got)
	}
	agents := u.Query()["colab-client-agent"]
	foundAgent, foundMode := false, false
	for _, a := range agents {
		if a == agentValue {
			foundAgent = true
		}
		if a == "ssh-mode-cmd" {
			foundMode = true
		}
	}
	if !foundAgent || !foundMode {
		t.Fatalf("agent params = %q; want %q and ssh-mode-cmd (url %q)", agents, agentValue, got)
	}
}

// P2: a missing ~/ identity must report the expanded path that was actually
// statted, not the unexpanded "~/..." spelling.
func TestIdentityMissingUsesExpandedHomePath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("COLAB_TEST_AGENT", "0")
	_, err := ResolveKey("~/definitely-missing-key")
	if err == nil {
		t.Fatal("want error for missing ~/ identity")
	}
	expanded := filepath.Join(home, "definitely-missing-key")
	if !strings.Contains(err.Error(), expanded) {
		t.Fatalf("error = %q; want expanded path %q", err.Error(), expanded)
	}
	if strings.Contains(err.Error(), "~/definitely") {
		t.Fatalf("error = %q; must not report the unexpanded ~/ spelling", err.Error())
	}
}

func waitForServerEvent(t *testing.T, srv *fakesshd.Server, typ string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, ev := range srv.Events() {
			if ev.Type == typ {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("server never saw %q event; events = %v", typ, srv.Events())
}

// DRIFT-07: session.Run must honour context cancellation locally, even when
// the connection's context is independent (here: background) and no
// termination-signal handler is involved.
func TestSessionRunRespectsContextCancellation(t *testing.T) {
	srv := newFakeServer(t, fakesshd.Options{ShellHold: 30 * time.Second})
	identity := writeKey(t)
	keyBytes, err := os.ReadFile(identity)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(keyBytes)
	if err != nil {
		t.Fatal(err)
	}
	key := KeyMaterial{Signers: []ssh.Signer{signer}}

	// The connection deliberately carries a background context, so only
	// runSSH's own ctx watcher can unblock session.Run.
	wsURL := BuildWSURL(srv.URL(), logx.NewSecret("TOK"), ModeInteractive, "test")
	nc, err := DialWS(context.Background(), wsURL, "ssh-ed25519 AAAA", "test", nil)
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer nc.Close()

	// A blocking stdin pipe keeps session.Run alive until cancellation.
	pipeR, pipeW := io.Pipe()
	defer func() { _ = pipeW.Close(); _ = pipeR.Close() }()
	cfg := Config{
		ProxyURL: srv.URL(), Stdin: pipeR, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{},
		HostKeyStore: newMemHostKeyStore(),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		_, _ = runSSH(ctx, nc, key, cfg, RemoteInteractiveCommand(), true, 0, false)
		close(done)
	}()
	waitForServerEvent(t, srv, "shell")
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("runSSH did not return after ctx cancellation (session.Run still blocked)")
	}
}

// BUG-09 (TTY path): a passphrase-protected default key prompts on a TTY
// warns-to writer and yields a signer; the passphrase is never echoed back.
func TestResolveKeyEncryptedPromptsOnTTY(t *testing.T) {
	t.Setenv("COLAB_TEST_AGENT", "0")
	oldTTY, oldRead := passphraseTTYHook, readPassphraseHook
	passphraseTTYHook = func(io.Writer) bool { return true }
	readPassphraseHook = func() ([]byte, error) { return []byte("pw12345"), nil }
	defer func() { passphraseTTYHook, readPassphraseHook = oldTTY, oldRead }()

	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeEncryptedKeyFile(t, filepath.Join(sshDir, "id_ed25519"), "pw12345")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	var warn bytes.Buffer
	got, err := ResolveKeyWithWriter("", &warn)
	if err != nil {
		t.Fatalf("ResolveKeyWithWriter: %v", err)
	}
	if got.Source != "id_ed25519" {
		t.Fatalf("source = %q; want id_ed25519", got.Source)
	}
	if len(got.Signers) != 1 {
		t.Fatalf("signers = %d; want 1 after TTY passphrase prompt", len(got.Signers))
	}
	if !strings.Contains(strings.ToLower(warn.String()), "passphrase") {
		t.Fatalf("prompt missing from warnings writer: %q", warn.String())
	}
	if strings.Contains(warn.String(), "pw12345") {
		t.Fatalf("passphrase leaked into warnings writer: %q", warn.String())
	}
}

// P2: the termination handler must cancel the run context BEFORE running the
// (potentially slow) --rm teardown, so the session unblocks immediately.
// E1/P2-2 runs that teardown on its own goroutine so a second signal can
// be observed during it; the ordering guarantee is preserved because
// cancel() executes synchronously before the goroutine is spawned — the
// test therefore waits for the teardown to actually run, then asserts
// what it observed.
func TestTerminationHandlerCancelsBeforeTeardown(t *testing.T) {
	var cancelled, interrupted atomic.Bool
	var teardownSawCancelled atomic.Bool
	teardownDone := make(chan struct{}, 1)
	td := NewTeardown(func(context.Context) error {
		teardownSawCancelled.Store(cancelled.Load())
		teardownDone <- struct{}{}
		return nil
	}, &bytes.Buffer{})
	h := terminationHandler(func() { cancelled.Store(true) }, td, &interrupted, nil)
	h(nil) // handler ignores the signal value
	select {
	case <-teardownDone:
	case <-time.After(3 * time.Second):
		t.Fatal("teardown did not run after first signal")
	}
	if !teardownSawCancelled.Load() {
		t.Fatal("teardown ran before cancellation; want cancel() first")
	}
	if !interrupted.Load() {
		t.Fatal("interrupted flag not set by handler")
	}
}
