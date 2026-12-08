// Command golab is an unofficial Go implementation of the Google Colab CLI.
package main

import (
	"context"
	"os"

	"github.com/20Youssef10/golab/internal/cli"
)

func main() {
	// ExecuteWithArgv0 preserves argv0 compatibility: a copy or link of this
	// binary named "golab-mcp" behaves as `golab mcp ...` for MCP-style
	// flags, so existing client configs keep working after the merge.
	os.Exit(cli.ExecuteWithArgv0(context.Background(), os.Args[0], os.Args[1:]))
}
