package cli

import (
	"context"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/20Youssef10/golab/internal/mcpserver"
)

// registerMCPCommand registers `golab mcp`, the embedded MCP server. Flag
// parsing is cobra's; validation, logging and serving are shared with the
// legacy golab-mcp shim and the argv0 dispatch via
// mcpserver.RunServe/ServeFlags. The command is annotated with
// noTTLEnforcementAnnotation so the root PersistentPreRunE neither expires
// sessions nor runs the update notice for this long-lived server process.
func registerMCPCommand(root *cobra.Command) {
	var transport, addr, golabBin, authToken string
	var allowInterfaces bool
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Serve golab as an MCP server (stdio or streamable HTTP)",
		Long: "Serve the golab CLI as a Model Context Protocol server over stdio " +
			"(default) or streamable HTTP.\n\n" +
			"This is the embedded replacement for the former golab-mcp binary: " +
			"`golab mcp --transport stdio` for desktop agents, or " +
			"`golab mcp --transport http --addr 127.0.0.1:8080` for HTTP clients. " +
			"A copy or link of the golab binary named golab-mcp behaves the same way.",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) > 0 {
				return usagef("golab mcp: unexpected arguments: %s", strings.Join(args, " "))
			}
			return nil
		},
		Annotations: map[string]string{noTTLEnforcementAnnotation: "true"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			code := mcpserver.RunServe(ctx, mcpserver.ServeOptions{
				Transport:       transport,
				Addr:            addr,
				GolabBin:        golabBin,
				AuthToken:       authToken,
				AllowInterfaces: allowInterfaces,
			}, "golab mcp", cmd.ErrOrStderr())
			if code == 0 {
				return nil
			}
			// RunServe already printed the diagnostic to stderr; carry only
			// the exit code so execute() does not print it twice.
			return exitf(code, "")
		},
	}
	f := cmd.Flags()
	f.StringVar(&transport, "transport", "stdio", "transport: stdio or http")
	f.StringVar(&addr, "addr", "127.0.0.1:8080", "HTTP listen address (http transport only; loopback by default)")
	f.StringVar(&golabBin, "golab-bin", "", "path to the golab binary (default: current executable)")
	// Default stays empty so help/error output can never echo the token;
	// RunServe falls back to GOLAB_MCP_AUTH_TOKEN via resolveAuthToken.
	f.StringVar(&authToken, "auth-token", "",
		"Bearer token required on every HTTP request (env GOLAB_MCP_AUTH_TOKEN)")
	f.BoolVar(&allowInterfaces, "allow-interfaces", false,
		"Permit wildcard HTTP binds (0.0.0.0, ::, empty host); requires --auth-token")
	root.AddCommand(cmd)
}

// ExecuteWithArgv0 is Execute plus argv0 compatibility dispatch for the
// merged binary: when the executable was invoked under the legacy name
// "golab-mcp" (a copy or link of the golab binary) with MCP-style flags, it
// behaves exactly as `golab mcp ...` so existing client configs pointing at
// golab-mcp keep working. cmd/golab passes os.Args[0]; library callers using
// Execute get no dispatch.
func ExecuteWithArgv0(ctx context.Context, argv0 string, args []string) int {
	return executeWithArgv0(ctx, argv0, args, os.Stdin, os.Stdout, os.Stderr)
}

func executeWithArgv0(ctx context.Context, argv0 string, args []string, in io.Reader, out, errOut io.Writer) int {
	if isMCPArgv0(argv0) && looksLikeMCPInvocation(args) {
		return mcpserver.ServeFlags(ctx, args, errOut, mcpserver.ServeFlagsOptions{
			Prog:     "golab mcp",
			Embedded: true,
		})
	}
	return execute(ctx, args, in, out, errOut)
}

// isMCPArgv0 reports whether argv0's base name, stripped of any .exe suffix,
// equals "golab-mcp". Both '/' and '\' count as separators so Windows paths
// (C:\tools\golab-mcp.exe) dispatch correctly on every host OS; the
// comparison is case-insensitive for Windows file names.
func isMCPArgv0(argv0 string) bool {
	base := argv0Base(argv0)
	if len(base) >= 4 && strings.EqualFold(base[len(base)-4:], ".exe") {
		base = base[:len(base)-4]
	}
	return strings.EqualFold(base, "golab-mcp")
}

func argv0Base(argv0 string) string {
	s := strings.TrimSpace(argv0)
	if i := strings.LastIndexAny(s, "/\\"); i >= 0 {
		return s[i+1:]
	}
	return s
}

// mcpServeFlags are the flag names the legacy golab-mcp binary accepted
// (plus help). Effectively-constant lookup table.
var mcpServeFlags = map[string]bool{
	"transport":        true,
	"addr":             true,
	"golab-bin":        true,
	"auth-token":       true,
	"allow-interfaces": true,
	"h":                true,
	"help":             true,
}

// mcpServeValueFlags are the serve flags that take a separate argv value
// (as opposed to booleans such as --allow-interfaces).
var mcpServeValueFlags = map[string]bool{
	"transport":  true,
	"addr":       true,
	"golab-bin":  true,
	"auth-token": true,
}

// looksLikeMCPInvocation reports whether args look like a golab-mcp server
// invocation (only serve flags, or no args for the stdio default) rather
// than a golab CLI invocation. The distinction matters when the merged
// binary runs under the golab-mcp name: the MCP runner's own self-calls
// (`--output json <command>`) and ordinary CLI commands must fall through
// to the CLI instead of being hijacked as server starts.
func looksLikeMCPInvocation(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return true
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			return false
		}
		name := strings.TrimLeft(arg, "-")
		hasValue := false
		if j := strings.Index(name, "="); j >= 0 {
			name, hasValue = name[:j], true
		}
		if name == "" || !mcpServeFlags[name] {
			return false
		}
		// Value-taking flags consume the next argv element, which is a
		// value (e.g. "stdio"), not a positional argument.
		if mcpServeValueFlags[name] && !hasValue {
			i++
		}
	}
	return true
}
