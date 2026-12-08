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
	// No ignores: launchSystemBrowser uses plain exec.Command precisely so
	// no Cmd.watchCtx goroutine can strand after a detached launch.
	goleak.VerifyTestMain(m)
}
