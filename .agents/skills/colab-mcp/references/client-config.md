# MCP client configuration and Inspector recipes

Install the server first: `go install github.com/20Youssef10/golab/cmd/golab@latest`, then serve it with `golab mcp`. Verified flags: `--transport stdio|http` (default `stdio`), `--addr :8080` (HTTP listen address), `--golab-bin PATH` (default the current `golab` executable), no token flag — set `GOLAB_MCP_AUTH_TOKEN` in the environment, `--allow-interfaces` (wildcard binds; requires a token). Streamable HTTP is served at `/mcp` and `/`; there is no `/sse` endpoint.

## Preferred: let the server install its own config

Call `colab_install_mcp` with an absolute `golab_bin`. `dry_run` defaults to `true`, so the first call only reports per-target outcomes; set `dry_run:false` and `confirm:true` to write. `mode:"manual"` returns a pasteable snippet and never writes.

```
{"agents":["all"],"golab_bin":"/absolute/path/to/golab"}
{"agents":["all"],"golab_bin":"/absolute/path/to/golab","dry_run":false,"confirm":true}
{"agents":["opencode"],"golab_bin":"/absolute/path/to/golab","mode":"manual"}
```

| Target | File | Entry |
|---|---|---|
| `opencode` | `~/.config/opencode/opencode.json` | `mcp.golab` = `{type:"local", command:[abs], environment:{}}` (HTTP `{type:"remote", url}`) |
| `claude-code` | `~/.claude.json` | `mcpServers.golab` (HTTP `{type:"http", url}`) |
| `cursor` | `~/.cursor/mcp.json` | `mcpServers.golab` (HTTP `{type:"http", url}`) |
| `gemini` | `~/.gemini/settings.json` | `mcpServers.golab` (HTTP `{httpUrl}`) |
| `codex` | `~/.codex/config.toml` | `[mcp_servers.golab]` (HTTP `url = "…"` only) |
| `vscode` | `<project>/.vscode/mcp.json` | `servers.golab` (HTTP `{type:"http", url}`) |

`claude-code` is Claude Code's user config `~/.claude.json`, **not** `~/.claude/settings.json` (settings/permissions) and **not** Claude Desktop's `claude_desktop_config.json`; configure Claude Desktop manually below. `transport:"http"` writes a client-native remote URL entry with no `command`/`args` (OpenCode `type:"remote"`, Gemini `httpUrl`, Claude Code/Cursor/VS Code `type:"http"`, Codex `url = "…"`), derived from `addr` (default `http://127.0.0.1:8080/mcp`); the server must already be listening there — the installer never spawns it. Stdio env maps are always empty; no credential is stored in either form. Writes are atomic, idempotent and preserve unrelated keys (JSONC comments/trailing commas tolerated on merge; Codex header comments and orphaned subtables handled). Restart the client after a write; 46 `colab_*` tools should appear.

Call `colab_install_skills` to copy the portable `colab-mcp` and `golab-operations` skill trees into `unified` (`~/.agents/skills/`), an agent's skills dir, `project` (`<project>/.agents/skills/`), or `all`. Same dry-run/confirm contract.

## Manual: Claude Desktop

Config file: macOS `~/Library/Application Support/Claude/claude_desktop_config.json`; Windows `%APPDATA%\Claude\claude_desktop_config.json`; Linux `~/.config/Claude/claude_desktop_config.json`. Use absolute paths; fully quit and restart the app after editing.

stdio (default, recommended for a local agent):

```json
{
  "mcpServers": {
    "golab": {
      "command": "/absolute/path/to/golab",
      "args": ["mcp", "--transport", "stdio"],
      "env": {}
    }
  }
}
```

Connect to an already-running HTTP server (start it separately with `golab mcp --transport http --addr 127.0.0.1:8080`; do not use a spawned `command`/`args` entry with `--transport http` — a spawned process must speak stdio):

```json
{
  "mcpServers": {
    "golab": {
      "type": "http",
      "url": "http://127.0.0.1:8080/mcp"
    }
  }
}
```

Some clients spell the HTTP transport `streamable-http` instead of `http`; use the value their docs require. Keep the listener on loopback unless TLS/auth is in place. Check the connector tool list after restart: 46 `colab_*` tools should appear. Claude Desktop writes stdio server stderr to `mcp-server-golab.log` in its log directory.

## Codex / VS Code Copilot / OpenCode

The installer targets Codex (`~/.codex/config.toml`), VS Code (`<project>/.vscode/mcp.json`) and OpenCode (`~/.config/opencode/opencode.json`, with the server under `mcp.golab`) directly; prefer it over hand-editing. Their config files differ, and so do the HTTP spellings: stdio = command + args + env (`["mcp","--transport","stdio"]`, OpenCode a `command` array under `type:"local"`); HTTP = a native remote entry with no spawned command (OpenCode `{type:"remote", url}`, Codex `url = "…"`, Gemini `{httpUrl}`, Claude Code/Cursor/VS Code `{type:"http", url}`). Never check credentials into a config file; neither form carries one. Do not add product-only skill directories or directives to a portable skill.

## Inspector CLI recipes

Requires a supported Node release for `@modelcontextprotocol/inspector`, exposed as `mcp-inspector` via `npx @modelcontextprotocol/inspector --cli`.

```bash
# stdio: launching the binary with no transport flag uses its stdio default
npx @modelcontextprotocol/inspector --cli /absolute/path/to/golab mcp \
  --method tools/list --protocol-era modern
npx @modelcontextprotocol/inspector --cli /absolute/path/to/golab mcp \
  --method tools/list --protocol-era legacy

# streamable HTTP: start the server, then point the Inspector at /mcp
golab mcp --transport http --addr :8080 &
npx @modelcontextprotocol/inspector --cli http://127.0.0.1:8080/mcp \
  --method tools/list --protocol-era modern --format json
npx @modelcontextprotocol/inspector --cli http://127.0.0.1:8080/mcp \
  --method initialize --protocol-era legacy

# read-only call, a gated install preview, then a confirmed write
npx @modelcontextprotocol/inspector --cli /absolute/path/to/golab mcp \
  --method tools/call --tool-name colab_status --tool-args-json '{}' --format json
npx @modelcontextprotocol/inspector --cli /absolute/path/to/golab mcp \
  --method tools/call --tool-name colab_install_mcp \
  --tool-args-json '{"agents":["opencode"],"golab_bin":"/abs/golab"}' --format json
npx @modelcontextprotocol/inspector --cli /absolute/path/to/golab mcp \
  --method tools/call --tool-name colab_install_mcp \
  --tool-args-json '{"agents":["opencode"],"golab_bin":"/abs/golab","dry_run":false,"confirm":true}' --format json
```

`--protocol-era` accepts `legacy`, `auto`, `modern`: use `modern` and `legacy` explicitly for compatibility checks (legacy tested to protocol `2025-06-18`), `auto` for normal operation. `--tool-args-json` passes an object verbatim; `--tool-arg key=value` coerces values as JSON. Inspector CLI exit codes: `0` success, `1` usage/unexpected, `2` no app (`--app-info`), `3` auth required, `4` unreachable, `5` tool error, `6` schema portability errors under `--strict`. In CI add `--stored-auth-only` so no interactive browser flow starts.

## Inspector gotchas

- `--config PATH` is a read-only session file; `--catalog PATH` is the writable server list (default `~/.mcp-inspector/mcp.json`). Neither combines with an ad-hoc target.
- Under `--cli`, when the command line starts with the target, everything before `--` is the target and everything after is Inspector options — the reverse of web/TUI mode.
- A URL whose path ends in neither `/mcp` nor `/sse` requires an explicit `--transport http`. The golab server itself has no `/sse` route; do not configure one.
- The Inspector stores managed secrets in the OS keychain, or unencrypted `~/.mcp-inspector/secrets.json` on headless Linux/Termux/containers. Do not paste inspector configs or captures into issues unreviewed.
- Generated completions: `mcp-inspector --cli --completion bash|zsh|fish`; regenerate after upgrades.
