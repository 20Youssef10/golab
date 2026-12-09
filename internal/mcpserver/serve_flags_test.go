package mcpserver_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/mcpserver"
)

func restoreDiscardLogger(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { _ = logx.Setup(false, false) })
}

func TestServeFlagsInvalidTransportUsesProgName(t *testing.T) {
	restoreDiscardLogger(t)
	for _, tc := range []struct {
		prog     string
		embedded bool
	}{
		{"golab mcp", true},
		{"golab-mcp", false},
	} {
		var errOut bytes.Buffer
		code := mcpserver.ServeFlags(context.Background(),
			[]string{"--transport", "bogus"}, &errOut,
			mcpserver.ServeFlagsOptions{Prog: tc.prog, Embedded: tc.embedded})
		if code != 2 {
			t.Errorf("%s: exit = %d, want 2", tc.prog, code)
		}
		want := tc.prog + ": --transport must be stdio or http"
		if !strings.Contains(errOut.String(), want) {
			t.Errorf("%s: stderr = %q, want %q", tc.prog, errOut.String(), want)
		}
	}
}

func TestServeFlagsHelpAndParseErrors(t *testing.T) {
	restoreDiscardLogger(t)
	// -h/--help is exit 0 with usage on stderr (stdout stays the JSON-RPC channel).
	var errOut bytes.Buffer
	code := mcpserver.ServeFlags(context.Background(), []string{"--help"}, &errOut,
		mcpserver.ServeFlagsOptions{Prog: "golab mcp", Embedded: true})
	if code != 0 {
		t.Fatalf("--help exit = %d, want 0", code)
	}
	// The standard flag package prints single-dash names; it accepts both
	// -flag and --flag spellings, exactly like the legacy golab-mcp binary.
	for _, want := range []string{"-transport", "-addr", "-golab-bin", "-allow-interfaces", "GOLAB_MCP_AUTH_TOKEN"} {
		if !strings.Contains(errOut.String(), want) {
			t.Errorf("--help output missing %q:\n%s", want, errOut.String())
		}
	}
	// B-08 (WS4 F-01): the removed flag must not appear in usage output.
	if strings.Contains(errOut.String(), "-auth-token") {
		t.Errorf("--help output must not mention the removed -auth-token flag:\n%s", errOut.String())
	}

	errOut.Reset()
	if code := mcpserver.ServeFlags(context.Background(), []string{"--nope"}, &errOut,
		mcpserver.ServeFlagsOptions{Prog: "golab-mcp", Embedded: false}); code != 2 {
		t.Fatalf("unknown flag exit = %d, want 2", code)
	}
	if !strings.Contains(errOut.String(), "flag provided but not defined") {
		t.Fatalf("unknown flag stderr = %q", errOut.String())
	}

	errOut.Reset()
	if code := mcpserver.ServeFlags(context.Background(),
		[]string{"--transport", "stdio", "extra"}, &errOut,
		mcpserver.ServeFlagsOptions{Prog: "golab mcp", Embedded: true}); code != 2 {
		t.Fatalf("unexpected arg exit = %d, want 2", code)
	}
	if !strings.Contains(errOut.String(), "unexpected arguments") {
		t.Fatalf("unexpected arg stderr = %q", errOut.String())
	}
}

// B-08 (WS4 F-01): --auth-token no longer exists on either entry point;
// passing it is an unknown-flag usage error (exit 2). The token is
// supplied only via GOLAB_MCP_AUTH_TOKEN. A pre-cancelled context keeps
// the pre-fix behaviour (flag accepted, clean exit 0) from blocking.
func TestServeFlagsRejectsAuthTokenFlag(t *testing.T) {
	restoreDiscardLogger(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var errOut bytes.Buffer
	code := mcpserver.ServeFlags(ctx,
		[]string{"--transport", "http", "--addr", "127.0.0.1:8080", "--auth-token", "canary-secret-argv"}, &errOut,
		mcpserver.ServeFlagsOptions{Prog: "golab mcp", Embedded: true})
	if code != 2 {
		t.Fatalf("--auth-token exit = %d, want 2 (stderr=%q)", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "flag provided but not defined") {
		t.Fatalf("stderr = %q, want an unknown-flag error", errOut.String())
	}
	if strings.Contains(errOut.String(), "canary-secret-argv") {
		t.Fatalf("supplied token value was echoed:\n%s", errOut.String())
	}
}

func TestRunServeInvalidTransport(t *testing.T) {
	restoreDiscardLogger(t)
	var errOut bytes.Buffer
	code := mcpserver.RunServe(context.Background(),
		mcpserver.ServeOptions{Transport: "bogus"}, "golab mcp", &errOut)
	if code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	if want := "golab mcp: --transport must be stdio or http"; !strings.Contains(errOut.String(), want) {
		t.Fatalf("stderr = %q, want %q", errOut.String(), want)
	}
}

// TestServeFlagsAuthTokenEnvFallback proves GOLAB_MCP_AUTH_TOKEN satisfies the
// wildcard-bind authentication gate (with a pre-cancelled context the server
// exits cleanly instead of refusing to bind).
// M1: the env token must never be echoed as a flag default in usage output.
func TestServeFlagsHelpDoesNotEchoEnvToken(t *testing.T) {
	t.Setenv("GOLAB_MCP_AUTH_TOKEN", "canary-secret-12345")
	var errOut bytes.Buffer
	code := mcpserver.ServeFlags(context.Background(), []string{"--help"}, &errOut,
		mcpserver.ServeFlagsOptions{Prog: "golab mcp", Embedded: true})
	if code != 0 {
		t.Fatalf("--help exit = %d, want 0 (stderr=%q)", code, errOut.String())
	}
	if strings.Contains(errOut.String(), "canary-secret-12345") {
		t.Fatalf("usage output echoes the env auth token:\n%s", errOut.String())
	}
}

func TestServeFlagsAuthTokenEnvFallback(t *testing.T) {
	restoreDiscardLogger(t)
	base := []string{"--transport", "http", "--addr", "0.0.0.0:0", "--allow-interfaces"}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var errOut bytes.Buffer
	code := mcpserver.ServeFlags(ctx, base, &errOut,
		mcpserver.ServeFlagsOptions{Prog: "golab mcp", Embedded: true})
	if code != 1 || !strings.Contains(errOut.String(), "GOLAB_MCP_AUTH_TOKEN") {
		t.Fatalf("without token: code=%d stderr=%q, want wildcard auth refusal", code, errOut.String())
	}

	t.Setenv("GOLAB_MCP_AUTH_TOKEN", "env-token")
	errOut.Reset()
	code = mcpserver.ServeFlags(ctx, base, &errOut,
		mcpserver.ServeFlagsOptions{Prog: "golab mcp", Embedded: true})
	if code != 0 {
		t.Fatalf("with env token: code=%d stderr=%q, want clean cancelled exit", code, errOut.String())
	}
}

// TestDefaultGolabBinIsCurrentExecutable: the embedded default is this
// process's own binary (here the test binary), never a bare PATH lookup.
func TestDefaultGolabBinIsCurrentExecutable(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Under `go test` the executable is named *.test, i.e. not golab-mcp,
	// so the embedded default must be the executable path itself.
	got := mcpserver.DefaultGolabBin()
	if got != exe {
		t.Fatalf("DefaultGolabBin() = %q, want executable %q", got, exe)
	}
	if filepath.Base(got) == "golab" {
		t.Fatal("DefaultGolabBin must not resolve bare golab on PATH in embedded mode")
	}
}
