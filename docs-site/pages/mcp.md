---
title: MCP server (42 tools)
lede: "A separate `golab-mcp` binary exposes the CLI to agents over stdio or streamable HTTP, with an explicit confirmation gate on every mutating call."
url: /mcp/
source_file: docs/USAGE.md
source_heading: 12. MCP server
---

42 tools: 20 read-only and 22 confirm-gated (some only when a write or billable flag is set). Code is sent on stdin, never in argv; string flags are emitted as `--name=value`; every mutating tool requires `confirm: true`. HTTP defaults to loopback and supports bearer-token auth.
