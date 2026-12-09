package update

import (
	"context"
	"testing"

	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/testing/ca"
	"go.uber.org/goleak"
)

// TestMain fails the package if any goroutine outlives the suite, and
// installs the virtual Sigstore trusted material shared by every test
// (moved here from helpers_test.go so the goleak gate has a single home,
// mirroring internal/runtime/testmain_test.go).
//
// This replaces the previous single-test goleak.VerifyNone check: per
// upstream goleak semantics VerifyNone only verifies goroutines at the end
// of its own (empty) test, whereas VerifyTestMain runs m.Run() and checks
// at the end of the whole test package — which is what the gate claims.
// The update check spawns no background workers of its own; its httptest
// servers are closed via t.Cleanup.
func TestMain(m *testing.M) {
	vs, err := ca.NewVirtualSigstore()
	if err != nil {
		panic(err)
	}
	testVS = vs
	setTrustedMaterialForTests(func(context.Context) (root.TrustedMaterial, error) { return vs, nil })
	goleak.VerifyTestMain(m)
}
