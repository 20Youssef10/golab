package sshx

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/20Youssef10/golab/internal/testutil/fakesshd"
)

// proxyCommandForHelper quotes the re-exec'd test-binary helper path as
// an OpenSSH ProxyCommand. Unix ssh runs ProxyCommand through a shell
// (single-quote the path); Windows ssh parses a command line (double-
// quote it). Paths needing escaping we cannot express confidently are
// skipped rather than guessed at blind.
func proxyCommandForHelper(t *testing.T, helper string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		// Windows OpenSSH rejects a double-quoted ProxyCommand passed via
		// -o ("invalid quotes", observed on windows CI): the quoting
		// layers (CreateProcess + ssh's own parser) compose badly. And a
		// bare backslash path fails at the next layer: ssh runs
		// ProxyCommand through sh, which eats backslashes as escapes
		// ("C:UsersRUNNER~1..." not found, also observed on windows CI).
		// A bare FORWARD-slash path needs no quoting and survives sh;
		// Windows APIs accept C:/... paths natively. Paths with spaces
		// or quotes are skipped rather than guessed at blind.
		if strings.ContainsAny(helper, "\"\r\n \t") {
			t.Skipf("helper path %q cannot be passed safely as a Windows ProxyCommand", helper)
		}
		return strings.ReplaceAll(helper, `\`, "/")
	}
	if strings.Contains(helper, "'") {
		t.Skipf("helper path %q cannot be single-quoted safely for a ProxyCommand", helper)
	}
	return "'" + helper + "'"
}

// E4: real-OpenSSH interop proof for the --proxy-mode bridge. Skipped
// when no system ssh exists. The system client is spawned with
// ProxyCommand pointing at this test binary re-exec'd as the bridge
// helper (see TestMain), against fakesshd's SSH-over-WS server with
// strict advertised-key auth (E7): byte-exact exec output comes back
// only if the bridge pumps raw SSH bytes the way OpenSSH drives it,
// and a key that does not match the advertised public line is refused.
// (--rm teardown on the SIGHUP-driven disconnect OpenSSH performs is
// covered in-process by the CLI tests; this helper path has no session
// store to tear down.)
func TestProxyCommandInteropWithSystemSSH(t *testing.T) {
	sshBin, err := exec.LookPath("ssh")
	if err != nil {
		t.Skipf("system OpenSSH client not available: %v", err)
	}
	helper, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Skipf("cannot absolutise test binary path: %v", err)
	}
	proxyCmd := proxyCommandForHelper(t, helper)

	keyPath := writeKey(t)
	pubLine, err := DerivePublicLine(keyPath)
	if err != nil {
		t.Fatalf("DerivePublicLine: %v", err)
	}
	srv := newFakeServer(t, fakesshd.Options{
		Output:            []byte("INTEROP-OK\n"),
		ExpectedPublicKey: pubLine,
	})

	emptyCfg := filepath.Join(t.TempDir(), "ssh_config_empty")
	if err := os.WriteFile(emptyCfg, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	knownHosts := filepath.Join(t.TempDir(), "known_hosts_golab")

	runSSH := func(identity string) (string, string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		args := []string{
			"-F", emptyCfg,
			"-o", "BatchMode=yes",
			"-o", "IdentitiesOnly=yes",
			"-o", "StrictHostKeyChecking=accept-new",
			"-o", "UserKnownHostsFile=" + knownHosts,
			"-o", "PasswordAuthentication=no",
			"-o", "PubkeyAuthentication=yes",
			"-i", identity,
			"-o", "ProxyCommand=" + proxyCmd,
			"root@127.0.0.1", "echo interop",
		}
		cmd := exec.CommandContext(ctx, sshBin, args...)
		cmd.Env = append(os.Environ(),
			"GOLAB_TEST_SSH_PROXY_HELPER=1",
			"GOLAB_TEST_SSH_PROXY_URL="+srv.URL(),
			"GOLAB_TEST_SSH_PROXY_TOKEN=TOK",
			"GOLAB_TEST_SSH_PROXY_PUBKEY="+pubLine,
		)
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		runErr := cmd.Run()
		return outBuf.String(), errBuf.String(), runErr
	}

	stdout, stderr, err := runSSH(keyPath)
	if err != nil {
		t.Fatalf("system ssh interop failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	if stdout != "INTEROP-OK\n" {
		t.Fatalf("system ssh stdout = %q; want byte-exact exec output %q (stderr:\n%s)", stdout, "INTEROP-OK\n", stderr)
	}
	var sawExec, sawAuth bool
	for _, ev := range srv.Events() {
		switch ev.Type {
		case "exec":
			if strings.Contains(ev.Command, "echo interop") {
				sawExec = true
			}
		case "auth":
			sawAuth = true
		}
	}
	if !sawExec {
		t.Fatalf("fake sshd never saw the interop exec: %+v", srv.Events())
	}
	if !sawAuth {
		t.Fatalf("fake sshd never saw an auth attempt: %+v", srv.Events())
	}

	// Strict auth: a different key than the advertised public line must
	// be refused by the fake (as real sshd would), not accepted.
	otherKey := writeKey(t)
	out, errStr, err := runSSH(otherKey)
	if err == nil {
		t.Fatalf("system ssh with a non-advertised key unexpectedly succeeded: stdout=%q stderr=%s", out, errStr)
	}
}
