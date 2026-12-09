package mcpserver

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/20Youssef10/golab/internal/logx"
)

// executablePath is a test seam (production: os.Executable). Like the other
// seams in this codebase it exists so default-binary resolution can be tested
// without depending on the test binary's own name or location.
var executablePath = os.Executable

// ServeOptions carries the parsed `golab mcp` / `golab-mcp` flags. An empty
// GolabBin is resolved by RunServe (current executable for the embedded
// binary; see DefaultGolabBin). There is deliberately no auth-token field
// (B-08): the HTTP bearer token comes only from GOLAB_MCP_AUTH_TOKEN (see
// resolveAuthToken), never from argv.
type ServeOptions struct {
	Transport       string
	Addr            string
	GolabBin        string
	AllowInterfaces bool
}

// ServeFlagsOptions selects the display name used in validation/error
// messages and the default --golab-bin resolution. Embedded is true for the
// merged golab binary (`golab mcp`, including argv0 dispatch); false for the
// legacy standalone golab-mcp shim, whose tools must call a separate golab
// binary.
type ServeFlagsOptions struct {
	Prog     string
	Embedded bool
}

// DefaultGolabBin resolves the golab executable the embedded MCP server
// spawns for tool calls when --golab-bin is not given: the current
// executable, so the merged binary invokes itself instead of relying on a
// PATH lookup for "golab".
//
// One compatibility case needs care: when the merged binary is invoked under
// the legacy name "golab-mcp" (a copy or link), spawning itself would
// re-enter MCP serve mode. A sibling "golab"/"golab.exe" beside it (the
// install-layout case) is therefore preferred. With no sibling the
// executable itself is still correct for the merged binary: the argv0
// dispatch in cmd/golab only treats MCP-style flags as a server invocation,
// so the runner's `--output json <command>` self-calls fall through to the
// CLI. If the executable path cannot be determined, it falls back to
// "golab" on PATH.
func DefaultGolabBin() string {
	exe, err := executablePath()
	if err != nil || strings.TrimSpace(exe) == "" {
		return "golab"
	}
	if isGolabMCPName(exe) {
		if sibling, ok := siblingGolabBin(exe); ok {
			return sibling
		}
	}
	return exe
}

// legacyDefaultGolabBin is the standalone golab-mcp shim's default: a sibling
// golab beside the shim if one exists, otherwise "golab" resolved on PATH at
// call time (the pre-merge behaviour). The shim binary cannot serve as the
// CLI subprocess, so it is never its own default.
func legacyDefaultGolabBin() string {
	exe, err := executablePath()
	if err != nil || strings.TrimSpace(exe) == "" {
		return "golab"
	}
	if sibling, ok := siblingGolabBin(exe); ok {
		return sibling
	}
	return "golab"
}

func siblingGolabBin(exe string) (string, bool) {
	dir := filepath.Dir(exe)
	for _, name := range []string{"golab", "golab.exe"} {
		cand := filepath.Join(dir, name)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand, true
		}
	}
	return "", false
}

// isGolabMCPName reports whether path's base name, stripped of any .exe
// suffix, equals "golab-mcp" (case-insensitively, for Windows).
func isGolabMCPName(p string) bool {
	base := filepath.Base(p)
	if len(base) >= 4 && strings.EqualFold(base[len(base)-4:], ".exe") {
		base = base[:len(base)-4]
	}
	return strings.EqualFold(base, "golab-mcp")
}

// resolveAuthToken returns the GOLAB_MCP_AUTH_TOKEN environment variable,
// trimmed. B-08 (WS4 F-01): the token is env-only — there is no flag
// source, so it never appears in argv. Callers must never log the result
// (Config.AuthToken is only compared, never printed).
func resolveAuthToken() string {
	return strings.TrimSpace(os.Getenv("GOLAB_MCP_AUTH_TOKEN"))
}

// RunServe is the shared serve path behind `golab mcp`, the argv0 dispatch,
// and the legacy golab-mcp shim. It performs the same validation and logging
// the former cmd/golab-mcp main did, with messages prefixed by prog
// ("golab mcp" for the embedded binary, "golab-mcp" for the shim), then
// delegates to Serve. It returns the process exit code instead of exiting so
// cobra commands and tests can map it.
//
// Validation failures exit 2; logger setup and Serve failures exit 1; a clean
// shutdown (context cancelled, stdio EOF) exits 0.
func RunServe(ctx context.Context, opts ServeOptions, prog string, stderr io.Writer) int {
	if ctx == nil {
		ctx = context.Background()
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if strings.TrimSpace(prog) == "" {
		prog = "golab mcp"
	}
	if err := logx.Setup(true, os.Getenv("COLAB_DEBUG") == "1"); err != nil {
		fmt.Fprintf(stderr, "%s: logger setup: %v\n", prog, err)
		return 1
	}
	transport := opts.Transport
	if transport == "" {
		transport = "stdio"
	}
	if transport != "stdio" && transport != "http" {
		fmt.Fprintln(stderr, prog+": --transport must be stdio or http")
		return 2
	}
	bin := strings.TrimSpace(opts.GolabBin)
	if bin == "" {
		bin = DefaultGolabBin()
	}
	if _, err := exec.LookPath(bin); err != nil {
		// A missing binary is not fatal at startup: tools/list must still work.
		logx.Logger().Warn("golab binary not found on PATH; tool calls will fail", "binary", bin)
	}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg := Config{
		GolabBin:        bin,
		AuthToken:       resolveAuthToken(),
		AllowInterfaces: opts.AllowInterfaces,
	}
	if err := Serve(ctx, cfg, transport, opts.Addr); err != nil {
		fmt.Fprintf(stderr, "%s: %s\n", prog, logx.Redact(err.Error()))
		return 1
	}
	return 0
}

// ServeFlags parses argv-style MCP flags with the standard flag package and
// runs the shared serve path. It is the entry point for the non-cobra
// binaries: the legacy cmd/golab-mcp shim (Embedded=false, Prog="golab-mcp")
// and the argv0 dispatch in the merged golab binary (Embedded=true,
// Prog="golab mcp"). flag-package semantics are preserved: -h/--help exits
// 0, unknown flags exit 2 and print usage to stderr. Positional arguments
// are rejected (exit 2) instead of being silently ignored.
func ServeFlags(ctx context.Context, args []string, stderr io.Writer, fo ServeFlagsOptions) int {
	if stderr == nil {
		stderr = os.Stderr
	}
	prog := strings.TrimSpace(fo.Prog)
	if prog == "" {
		prog = "golab mcp"
	}
	fs := flag.NewFlagSet(prog, flag.ContinueOnError)
	fs.SetOutput(stderr)
	transport := fs.String("transport", "stdio", "transport: stdio or http")
	addr := fs.String("addr", "127.0.0.1:8080", "HTTP listen address (http transport only; loopback by default)")
	var binUsage string
	defaultBin := ""
	if fo.Embedded {
		binUsage = "path to the golab binary (default: current executable)"
	} else {
		defaultBin = legacyDefaultGolabBin()
		binUsage = "path to the golab binary (defaults to golab on PATH)"
	}
	bin := fs.String("golab-bin", defaultBin, binUsage)
	// B-08 (WS4 F-01): no -auth-token flag. The bearer token is env-only
	// (GOLAB_MCP_AUTH_TOKEN, read by resolveAuthToken) so it never appears
	// in argv, where any local user could read it via ps.
	allowInterfaces := fs.Bool("allow-interfaces", false,
		"Permit wildcard HTTP binds (0.0.0.0, ::, empty host); requires GOLAB_MCP_AUTH_TOKEN")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "%s: unexpected arguments: %s\n", prog, strings.Join(fs.Args(), " "))
		return 2
	}
	return RunServe(ctx, ServeOptions{
		Transport:       *transport,
		Addr:            *addr,
		GolabBin:        *bin,
		AllowInterfaces: *allowInterfaces,
	}, prog, stderr)
}
