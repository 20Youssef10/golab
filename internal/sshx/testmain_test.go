package sshx

import (
	"context"
	"fmt"
	"os"
	"testing"

	"go.uber.org/goleak"

	"github.com/20Youssef10/golab/internal/logx"
)

// TestMain fails the package if any goroutine outlives the suite. SSH sessions
// start proxy-copy and resize-watcher goroutines (proxy.go, session.go); a
// survivor would keep the CLI alive after the session ends (AUDIT-03 §4.2).
func TestMain(m *testing.M) {
	// E4: the test binary doubles as the golab ssh --proxy-mode helper
	// process for the system-OpenSSH interop test (proxy_interop_test.go).
	// When GOLAB_TEST_SSH_PROXY_HELPER=1 the binary is a re-exec'd
	// ProxyCommand child, not a test run: it bridges stdio to the fake
	// sshd and exits here, before any test or goleak check runs (the
	// mcpserver fake-golab pattern). No session store is involved: the
	// parent test passes the fake's URL, a fake token and the advertised
	// public line through the environment.
	if os.Getenv("GOLAB_TEST_SSH_PROXY_HELPER") == "1" {
		os.Exit(runSSHProxyHelper())
	}
	// x/crypto/ssh's agent client starts a pipeline readLoop per connection;
	// its lifecycle belongs to x/crypto/ssh, not to golab, and it is observed
	// on macOS CI. The golab agent-signers cache is closable since E3
	// (CloseAgentSigners in keys.go) and the Unix cache tests close it, but
	// other tests may still dial a real agent and leave the deliberate
	// process-lifetime cache in place, so this narrow ignore stays. Ignore
	// ONLY that one library function; all other goroutines are still
	// checked.
	goleak.VerifyTestMain(m, goleak.IgnoreAnyFunction("golang.org/x/crypto/ssh/agent.(*pipeline).readLoop"))
}

// runSSHProxyHelper is the re-exec'd golab ssh --proxy-mode stand-in: dial
// the fake sshd's WebSocket endpoint and pump stdio through bridgeProxy,
// exactly as Runner's proxy mode does. It returns the process exit code.
func runSSHProxyHelper() int {
	url := os.Getenv("GOLAB_TEST_SSH_PROXY_URL")
	token := os.Getenv("GOLAB_TEST_SSH_PROXY_TOKEN")
	pub := os.Getenv("GOLAB_TEST_SSH_PROXY_PUBKEY")
	if url == "" || pub == "" {
		fmt.Fprintln(os.Stderr, "[test-helper] missing GOLAB_TEST_SSH_PROXY_URL or _PUBKEY")
		return 2
	}
	conn, err := DialWS(context.Background(),
		BuildWSURL(url, logx.NewSecret(token), ModeProxy, DefaultClientAgent()),
		pub, DefaultClientAgent(), nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[test-helper] dial: %s\n", logx.Redact(err.Error()))
		return 1
	}
	defer func() { _ = conn.Close() }()
	return bridgeProxy(context.Background(), conn, Config{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
	})
}
