// Command golab-mcp serves the golab CLI as a Model Context Protocol server.
//
// Deprecated shim kept for the v0.6.0 merge release: the MCP server is now
// embedded in the golab binary as `golab mcp --transport stdio` (or http).
// This standalone binary remains only so existing installs that carry a
// separate golab-mcp file keep working for one more release; it delegates
// all flag parsing and serving to the shared embedded path in
// internal/mcpserver. New installs must use `golab mcp`.
package main

import (
	"context"
	"os"

	"github.com/20Youssef10/golab/internal/mcpserver"
)

func main() {
	// Embedded=false: this shim cannot act as the golab subprocess its tools
	// spawn, so --golab-bin keeps its legacy resolution (sibling golab, else
	// golab on PATH) rather than defaulting to this executable.
	os.Exit(mcpserver.ServeFlags(context.Background(), os.Args[1:], os.Stderr,
		mcpserver.ServeFlagsOptions{Prog: "golab-mcp", Embedded: false}))
}
