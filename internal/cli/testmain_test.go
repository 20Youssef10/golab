package cli

import (
	"testing"

	"go.uber.org/goleak"
)

// TestMain fails the package if any goroutine outlives the suite. The CLI
// drives kernel executions, watch loops, the auto-update notice and keyring
// probes; a survivor would keep a fire-and-forget process alive after its
// work is done (AUDIT-05 Track 5 item 1, mirroring runtime/sshx/repl).
func TestMain(m *testing.M) {
	// launchSystemBrowser uses plain exec.Command precisely so no
	// Cmd.watchCtx goroutine can strand after a detached launch — hence no
	// browser-related ignores. The single exception mirrors
	// internal/sshx/testmain_test.go: the deliberate process-lifetime SSH
	// agent signers cache (B-11) can dial a real agent during key
	// resolution tests (observed on macOS CI, where SSH_AUTH_SOCK exists),
	// and x/crypto/ssh's pipeline readLoop lifecycle belongs to that
	// library, not to golab. The cache is closable since E3
	// (sshx.CloseAgentSigners), but the CLI keeps the process-lifetime
	// default, so this ignore stays. Ignore ONLY that one library
	// function; all other goroutines are still checked.
	goleak.VerifyTestMain(m, goleak.IgnoreAnyFunction("golang.org/x/crypto/ssh/agent.(*pipeline).readLoop"))
}
