package auth

import (
	"testing"

	"go.uber.org/goleak"
)

// TestMain fails the package if any goroutine outlives the suite. The auth
// package drives token-refresh HTTP exchanges and keyring probes; a survivor
// would keep a fire-and-forget CLI process alive after its work is done
// (AUDIT-05 Track 5 item 1, mirroring runtime/sshx/repl).
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}
