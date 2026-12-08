---
title: MCP server (46 tools)
lede: "`golab mcp` exposes the CLI to agents over stdio or streamable HTTP from the same binary, with an explicit confirmation gate on every mutating call."
url: /mcp/
source_file: docs/USAGE.md
source_heading: 12. MCP server
---

46 tools: 22 read-only and 24 confirm-gated (some only when a write or billable flag is set). Code is sent on stdin, never in argv; string flags are emitted as `--name=value`; every mutating tool requires `confirm: true`. HTTP defaults to loopback and supports bearer-token auth.
