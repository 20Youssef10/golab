package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/20Youssef10/golab/internal/logx"
)

// restoreDiscardLogger undoes the process-wide logx.Setup(true, ...) that the
// embedded MCP serve path performs, so later tests keep the discard default.
func restoreDiscardLogger(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { _ = logx.Setup(false, false) })
}

func TestMCPCommandRegistered(t *testing.T) {
	var out, errOut bytes.Buffer
	root := NewRootCommand(strings.NewReader(""), &out, &errOut)
	cmd, _, err := root.Find([]string{"mcp"})
	if err != nil || cmd == nil {
		t.Fatalf("mcp command not found: cmd=%v err=%v", cmd, err)
	}
	if cmd.Name() != "mcp" {
		t.Fatalf("command name = %q, want mcp", cmd.Name())
	}
	for _, flag := range []string{"transport", "addr", "golab-bin", "allow-interfaces"} {
		if cmd.Flags().Lookup(flag) == nil {
			t.Errorf("mcp flag --%s not registered", flag)
		}
		if cmd.PersistentFlags().Lookup(flag) != nil {
			t.Errorf("mcp flag --%s must be local, not persistent", flag)
		}
	}
	// B-08 (WS4 F-01): the bearer token must never be accepted on the
	// command line (argv is world-readable via ps//proc); it is env-only
	// via GOLAB_MCP_AUTH_TOKEN.
	if cmd.Flags().Lookup("auth-token") != nil {
		t.Error("mcp flag --auth-token must not be registered (env-only token, B-08)")
	}
	if got := cmd.Flags().Lookup("transport").DefValue; got != "stdio" {
		t.Errorf("transport default = %q, want stdio", got)
	}
	if got := cmd.Flags().Lookup("addr").DefValue; got != "127.0.0.1:8080" {
		t.Errorf("addr default = %q, want 127.0.0.1:8080", got)
	}
	// The MCP server must not trigger session-expiry enforcement or the
	// update notice: it is a long-lived server, not a session command.
	if !suppressed(cmd) {
		t.Error("mcp command must carry the no-TTL-enforcement annotation")
	}
}

func TestMCPCommandHelpListsFlags(t *testing.T) {
	restoreDiscardLogger(t)
	h := newHarness(t)
	if code := h.run(t, "", "mcp", "--help"); code != 0 {
		t.Fatalf("mcp --help exit = %d, stderr=%q", code, h.stderr.String())
	}
	body := h.stdout.String()
	for _, want := range []string{"--transport", "--addr", "--golab-bin", "--allow-interfaces", "GOLAB_MCP_AUTH_TOKEN"} {
		if !strings.Contains(body, want) {
			t.Errorf("mcp help missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "--auth-token") {
		t.Errorf("mcp help must not mention the removed --auth-token flag:\n%s", body)
	}
}

// M1: the env token must never be echoed as the cobra flag default in help.
func TestMCPHelpDoesNotEchoEnvToken(t *testing.T) {
	restoreDiscardLogger(t)
	t.Setenv("GOLAB_MCP_AUTH_TOKEN", "canary-secret-67890")
	h := newHarness(t)
	if code := h.run(t, "", "mcp", "--help"); code != 0 {
		t.Fatalf("mcp --help exit = %d, stderr=%q", code, h.stderr.String())
	}
	for _, body := range []string{h.stdout.String(), h.stderr.String()} {
		if strings.Contains(body, "canary-secret-67890") {
			t.Fatalf("mcp help echoes the env auth token:\n%s", body)
		}
	}
}

func TestMCPCommandInvalidTransport(t *testing.T) {
	restoreDiscardLogger(t)
	h := newHarness(t)
	if code := h.run(t, "", "mcp", "--transport", "bogus"); code != 2 {
		t.Fatalf("invalid transport exit = %d, want 2 (stderr=%q)", code, h.stderr.String())
	}
	if want := "golab mcp: --transport must be stdio or http"; !strings.Contains(h.stderr.String(), want) {
		t.Fatalf("stderr = %q, want %q", h.stderr.String(), want)
	}
	if h.stdout.Len() != 0 {
		t.Fatalf("stdout must stay empty on validation error, got %q", h.stdout.String())
	}
}

func TestMCPCommandRejectsUnknownFlagAndPositionalArg(t *testing.T) {
	restoreDiscardLogger(t)
	h := newHarness(t)
	if code := h.run(t, "", "mcp", "--bogus"); code != 2 {
		t.Fatalf("unknown flag exit = %d, want 2", code)
	}
	if code := h.run(t, "", "mcp", "extra"); code != 2 {
		t.Fatalf("positional arg exit = %d, want 2 (stderr=%q)", code, h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "golab mcp: unexpected arguments") {
		t.Fatalf("positional stderr = %q", h.stderr.String())
	}
}

// B-08 (WS4 F-01): --auth-token no longer exists on either entry point;
// passing it is an unknown-flag usage error (exit 2) and the supplied
// value must not be echoed. The token is supplied only via the
// GOLAB_MCP_AUTH_TOKEN environment variable.
func TestMCPCommandRejectsAuthTokenFlag(t *testing.T) {
	restoreDiscardLogger(t)
	h := newHarness(t)
	if code := h.run(t, "", "mcp", "--transport", "http", "--addr", "127.0.0.1:8080", "--auth-token", "canary-secret-argv"); code != 2 {
		t.Fatalf("--auth-token exit = %d, want 2 (stderr=%q)", code, h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "unknown flag") {
		t.Fatalf("stderr = %q, want an unknown-flag error", h.stderr.String())
	}
	if strings.Contains(h.stdout.String()+h.stderr.String(), "canary-secret-argv") {
		t.Fatalf("supplied token value was echoed:\n%s%s", h.stdout.String(), h.stderr.String())
	}
}

func TestIsMCPArgv0(t *testing.T) {
	for _, tc := range []struct {
		argv0 string
		want  bool
	}{
		{"golab-mcp", true},
		{"/usr/bin/golab-mcp", true},
		{"/usr/local/bin/golab-mcp.exe", true},
		{"./golab-mcp", true},
		{`C:\tools\golab-mcp.exe`, true},
		{`C:\tools\GOLAB-MCP.EXE`, true},
		{"/usr/bin/golab", false},
		{"golab", false},
		{"./golab.exe", false},
		{"/usr/bin/golab-mcp2", false},
		{"golab-mcp.exe.tmp", false},
		{"/usr/bin/my-golab-mcp", false},
		{"", false},
	} {
		if got := isMCPArgv0(tc.argv0); got != tc.want {
			t.Errorf("isMCPArgv0(%q) = %v, want %v", tc.argv0, got, tc.want)
		}
	}
}

func TestLooksLikeMCPInvocation(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{"no args defaults to stdio", nil, true},
		{"long stdio", []string{"--transport", "stdio"}, true},
		{"single dash legacy", []string{"-transport", "http", "-addr", ":8080"}, true},
		{"equals form", []string{"--transport=http", "--addr=127.0.0.1:9"}, true},
		{"help", []string{"--help"}, true},
		{"short help", []string{"-h"}, true},
		{"all flags", []string{"--golab-bin", "/bin/golab", "--allow-interfaces"}, true},
		{"removed auth-token flag", []string{"--auth-token", "x"}, false},
		{"runner self-call", []string{"--output", "json", "sessions"}, false},
		{"cli subcommand", []string{"sessions"}, false},
		{"root help flag is not serve flag", []string{"--explain", "sessions"}, false},
	} {
		if got := looksLikeMCPInvocation(tc.args); got != tc.want {
			t.Errorf("%s: looksLikeMCPInvocation(%v) = %v, want %v", tc.name, tc.args, got, tc.want)
		}
	}
}

func TestExecuteWithArgv0DispatchesMCPServe(t *testing.T) {
	restoreDiscardLogger(t)
	for _, argv0 := range []string{"/usr/bin/golab-mcp", "/usr/bin/golab-mcp.exe", `C:\tools\golab-mcp.exe`} {
		var out, errOut bytes.Buffer
		code := executeWithArgv0(context.Background(), argv0,
			[]string{"--transport", "bogus"}, strings.NewReader(""), &out, &errOut)
		if code != 2 {
			t.Errorf("%s: exit = %d, want 2", argv0, code)
		}
		if want := "golab mcp: --transport must be stdio or http"; !strings.Contains(errOut.String(), want) {
			t.Errorf("%s: stderr = %q, want %q", argv0, errOut.String(), want)
		}
		if out.Len() != 0 {
			t.Errorf("%s: stdout must stay pure, got %q", argv0, out.String())
		}
	}
}

func TestExecuteWithArgv0Help(t *testing.T) {
	restoreDiscardLogger(t)
	var out, errOut bytes.Buffer
	code := executeWithArgv0(context.Background(), "golab-mcp",
		[]string{"--help"}, strings.NewReader(""), &out, &errOut)
	if code != 0 {
		t.Fatalf("golab-mcp --help exit = %d, stderr=%q", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "-transport") {
		t.Fatalf("help output = %q, want -transport listed (flag-package style)", errOut.String())
	}
}

func TestExecuteWithArgv0NonMCPArgsFallThroughToCLI(t *testing.T) {
	restoreDiscardLogger(t)
	var out, errOut bytes.Buffer
	code := executeWithArgv0(context.Background(), "/usr/bin/golab-mcp",
		[]string{"--bogus-root-flag"}, strings.NewReader(""), &out, &errOut)
	if code != 2 {
		t.Fatalf("fallthrough exit = %d, want 2 (cobra flag error)", code)
	}
	if strings.Contains(errOut.String(), "golab mcp:") {
		t.Fatalf("non-MCP args must fall through to the CLI, got %q", errOut.String())
	}
	if !strings.Contains(errOut.String(), "unknown flag") {
		t.Fatalf("fallthrough stderr = %q, want cobra unknown-flag error", errOut.String())
	}
}
