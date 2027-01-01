# Using the golab MCP server

This server exposes the `golab` CLI as MCP tools over stdio (`--transport stdio`)
or streamable HTTP (`--transport http --addr 127.0.0.1:8080`, endpoint `/mcp`; a
wildcard address such as `:8080` is refused unless `--allow-interfaces` and
`GOLAB_MCP_AUTH_TOKEN` are both set). It is
the `golab mcp` subcommand of the single `golab` binary (a copy named
`golab-mcp` still dispatches to it) and invokes that binary by default
(override with `--golab-bin`). It exposes **46 tools**.

## Safety contract

- Read-only tools (`colab_sessions`, `colab_status`, `colab_usage`, `colab_cost`,
  `colab_ps`, `colab_cat`, `colab_tail`, `colab_grep`, `colab_du`, `colab_find`,
  `colab_logs`, `colab_wait`, `colab_jobs`, `colab_doctor`, `colab_compat`,
  `colab_ls`, `colab_budget`, `colab_audit`, `colab_state`, `colab_log`, and
  `colab_update` with `action:"check"` / `colab_bundle_verify` without `env`)
  are annotated `readOnlyHint` and never require confirmation.
- Billable or destructive tools (`colab_new`, `colab_exec`, `colab_run`,
  `colab_stop`, `colab_fetch`, `colab_resume`, `colab_upload`, `colab_download`,
  `colab_rm`, `colab_restart_kernel`, `colab_env_freeze`, `colab_attach`,
  `colab_install`, `colab_drivemount`, `colab_detach`, `colab_bundle_record`,
  plus `colab_sync` with `apply:true` and `colab_bundle_verify` with
  `env:true`) require `confirm: true`. Without it the tool returns `isError`
  and no subprocess is started. `colab_resume` recovers an interrupted
  execution's output without resubmitting code.
- Where the CLI refuses a non-TTY call without `--yes` (`colab_reap` when
  `dry_run:false`, `colab_stop` with `all:true`, `colab_drivemount` without
  `wait_for_consent`), the tool forwards `--yes` only on `confirm: true`.
- `colab_reap` is a dry-run by default. Setting `dry_run: false` makes it
  destructive and requires `confirm: true`.
- `colab_update` with `action:"install"` verifies and installs a signed release
  (`golab update --install --yes`) and requires `confirm: true`. `action:"check"`
  is read-only. The tool never handles tokens.
- `colab_install_mcp` writes MCP config for `opencode` (`mcp.golab` in
  `opencode.json`), `claude-code` (`~/.claude.json`), `cursor`, `gemini`,
  `codex` and `vscode`. With `transport:"http"` it writes each client's native
  remote URL entry and no spawned `command` (OpenCode `type:"remote"`, Gemini
  `httpUrl`, Claude Code/Cursor/VS Code `type:"http"`, Codex `url =`). `dry_run` defaults to true; `mode:"manual"`
  returns a snippet and writes nothing. A write (`dry_run:false` in auto mode)
  requires `confirm: true`, is atomic (temp + fsync + rename, `.bak`, mode
  preserved), is idempotent and never clobbers unrelated keys. It never stores
  credentials — every `env` is empty.
- `colab_install_skills` copies only the two portable skill trees
  (`colab-mcp`, `golab-operations`) into `unified`, a specific agent dir,
  `project`, or `all`. `dry_run` defaults to true; a write requires
  `confirm: true`. Unknown or path-shaped targets are rejected.
- Code passed to `colab_exec` travels on stdin, never in argv or a shell.
  Credential names passed via `secret` are resolved by the CLI; values are
  never echoed in tool results.
- Cancelling an MCP request cancels the underlying `golab` subprocess.
- All stdout in stdio mode is reserved for JSON-RPC. Diagnostics go to stderr.

## Accounts and local file access

- **Accounts:** every tool runs the CLI with the server process's default
  account (`GOLAB_ACCOUNT` / the active profile). No tool takes an `account`
  argument, so one server serves one account; start a second server with a
  different `GOLAB_ACCOUNT` to work with another account.
- **Local files:** the notebook tools (`colab_nb_*`) and the `file`/`script`
  arguments of `colab_exec`/`colab_run`/`colab_detach` read local paths with
  the server process's own filesystem permissions. Run the server under a
  restricted OS user if that scope matters to you.

## Typical workflow

1. `colab_sessions` — check for an existing runtime.
2. `colab_status` — inspect one runtime.
3. `colab_new` with `confirm: true` — allocate only when needed.
4. `colab_exec` with `code` and `confirm: true` — run Python on the VM.
5. `colab_stop` with `confirm: true` — release the runtime when finished.

`colab_run` performs allocation, execution and teardown in one call; it is
billable and always requires `confirm: true`.

## Setting up a client

1. Call `colab_install_mcp` with `agents: ["all"]`, an absolute `golab_bin`, and
   the default `dry_run: true` to preview every target.
2. Present the per-target outcomes to the user; then call again with
   `dry_run: false` and `confirm: true` to write.
3. Call `colab_install_skills` with `targets: ["all"]` (or a specific agent),
   preview first, then confirm to copy the two portable skills.
4. Restart the client; `tools/list` should show 46 tools.

Use `mode: "manual"` instead of a write to obtain a pasteable snippet. Use
`colab_update` with `action: "check"` to preview a release, and with
`action: "install", confirm: true` to apply it.

## Result shapes

The 40 subprocess tools return `command`, `exit_code`, `output` (redacted
stdout) and `diagnostics` (redacted stderr). The six local tools never start a
subprocess. The two installer tools (`colab_install_mcp`,
`colab_install_skills`) return `kind`, `mode`, `dry_run` and a `targets` array
with per-target `target`, `path`, `outcome` (`snippet` | `would-write` |
`written` | `error`) and optional `snippet`, `backup` or `error`. The four
notebook cell tools (`colab_nb_list_cells`, `colab_nb_read_cell`,
`colab_nb_edit_cell`, `colab_nb_insert_cell`) return the notebook `path` plus
either a `cells` array (with `cell_count` for `colab_nb_list_cells`) or, for
the two writing tools, the written cell's `index` and `id` (plus `cell_type`
for `colab_nb_edit_cell`, `cell_count` for `colab_nb_insert_cell`). Every
shape is exposed as structured content and text content; raw argv is never
returned.
