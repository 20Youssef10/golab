# Codebase map — 2026-12-09 audit (workstream 1)

> HEAD `3d9b024` on `main` (subject: `fix(sync): ensure remote parent
> directories before nested uploads`). Every count below was recomputed at
> HEAD by the command shown in §5; nothing was copied from
> `docs/CONFORMANCE.md` (whose counts are stale — see A6). Where docs and
> code disagree, code wins and the drift is flagged in §6. Labels:
> **verified** = observed in code or by a recorded command;
> **inferred** = reasoned from structure, not directly executed.
> British English throughout. No application code was changed.

## 1. Binaries and package map

Two binaries exist in source, but only one ships in release archives
(`.goreleaser.yaml:36-38` builds `main: ./cmd/golab`, `binary: golab` — **verified**):

| Binary | Entry flow |
|---|---|
| `cmd/golab` (`main.go:11-16`) | `cli.ExecuteWithArgv0(ctx, os.Args[0], os.Args[1:])`. If argv0 is `golab-mcp` **and** args look like MCP serve flags, dispatch straight to `mcpserver.ServeFlags(Embedded: true)` (`internal/cli/mcp.go:82-89`); otherwise `execute()` → `NewRootCommand` → `registerCommands` (`internal/cli/root.go:218,263-266`). |
| `cmd/golab-mcp` (`main.go:18-24`) | Deprecated shim (its own comment, lines 3–8): delegates to `mcpserver.ServeFlags(Embedded: false, Prog: "golab-mcp")`. Not built by GoReleaser; kept so old installs/`go install …/cmd/golab-mcp` keep working. |

Composition root: `internal/app.New` (`internal/app/app.go:107`) wires
account → state → auth → runtime → trace, lazily builds the control-plane
client in `ColabClient` (`app.go:280`), and exposes `RuntimeFor`,
`ContentsFor`, `GetSession`, `ResolveSession`, `SyncSessions`. The CLI
builds it in `PersistentPreRunE` (`internal/cli/root.go:90-124`) unless
deps are injected via `WithDeps` (`root.go:29`).

Boundary checks (verified by `go list -f '{{.ImportPath}}|{{join .Imports ","}}' ./...`, §7):

- Only `cmd/golab` imports `internal/cli` — `grep -Rn 'golab/internal/cli'`
  over all Go files hits exactly `cmd/golab/main.go:8`. **Compliant.**
- Protocol packages never import `state`/`cli` (non-test imports):
  `colabapi` → `logx` only; `runtime` → `logx` only;
  `contents` → `logx, platform`; `sshx` → `logx, platform, version`.
  **Compliant** (`detach` also complies: `platform` only).
- `internal/cli` imports 30 internal packages (everything except
  `agentinstall` — reached only via `mcpserver` — and the three testutil
  fakes, which are test-only imports).

### Package table (37 packages from `go list ./...`: 2 cmd + 35 internal)

“Depends on” lists internal imports only. Test counts are
`*_test.go` files (TestGoFiles + XTestGoFiles).

| Package | Purpose (from package comment) | Key files | Tests | Depends on |
|---|---|---|---|---|
| `cmd/golab` | CLI binary entry | `main.go` | 0 | `cli` |
| `cmd/golab-mcp` | Deprecated standalone MCP shim | `main.go` | 0 | `mcpserver` |
| `internal/account` | Named profiles, isolated per-account state | `account.go`, `names.go`, `cleanup.go` | 2 | `platform`, `state` |
| `internal/agentinstall` | Writes MCP config + Agent Skills to agent dirs | `agentinstall.go` (+ embedded `skills/`) | 1 | `platform` |
| `internal/agentout` | Stable `golab/1` structured-output schema (info/output/error events, cell writer) | `agentout.go` | 3 | `logx` |
| `internal/app` | Composition root (`Deps`, `Config`, `New`) | `app.go`, `session_default.go` | 5 | `account, auth, colabapi, contents, history, logx, platform, render, runtime, state, trace, update, version` |
| `internal/auditsec` | Local, secret-free security report | `auditsec.go` | 2 | `logx, state, update` |
| `internal/auth` | OAuth2 + ADC providers, token store/scope modes | `auth.go`, `oauth2.go`, `adc.go`, `tokenstore.go`, `scopes.go`, `logout.go`, `doc.go` | 11 | `logx, platform` |
| `internal/budget` | Advisory CU budget guard (`Policy`, `Check`, `LoadProfile`) | `budget.go` | 2 | `colabapi` |
| `internal/bundle` | Provenance manifests: hash inputs, record/verify | `bundle.go`, `run.go` | 2 | `logx, platform` |
| `internal/cli` | Cobra command layer: flags, session resolution, exit-code mapping | 50 non-test files incl. `root.go`, `register.go`, `errors.go` | 61 | 30 internal pkgs (see §1) |
| `internal/colabapi` | Control-plane client (assign/list/usage/public API) | `client.go`, `public.go`, `types.go`, `errors.go`, `env.go`, `doc.go` | 5 (2+3 xtest) | `logx` |
| `internal/compat` | Compare CLI surface vs embedded snapshot | `compat.go`, `refresh.go`, `upstream.json` (embedded) | 2 | `logx, platform, version` |
| `internal/contents` | Jupyter Contents API subset (upload/download), chunking | `contents.go`, `recursive.go`, `doc.go` | 5 | `logx, platform` |
| `internal/cost` | Persists CU samples (`GET /tun/m/ccu-info`), CU-only | `cost.go` | 1 | `platform` |
| `internal/detach` | Detached-run payloads + local manifest (ADR-001, no daemon) | `detach.go` | 1 | `platform` |
| `internal/doctor` | Read-only GET connectivity probe; GCP-project checks | `doctor.go`, `gcp_project.go` | 3 | `colabapi, logx, platform` |
| `internal/doctorfix` | `doctor --fix` safe local remediations | `doctorfix.go` | 2 | `platform` |
| `internal/envlock` | Freeze/compare VM env (lockfile) | `envlock.go` | 1 | `logx` |
| `internal/history` | Per-session JSONL event log + export | `logger.go`, `event.go`, `export.go`, `doc.go` | 2 | `logx, nb, platform, state` |
| `internal/logx` | `Secret` type, redaction, slog setup | `logx.go` | 2 | — (leaf) |
| `internal/mcpserver` | MCP server over official Go SDK; tools spawn `golab` subprocess | `mcpserver.go`, `tools.go`, `nbtools.go`, `runner.go`, `serve_flags.go` (+ embedded `docs/`) | 6 (2+4 xtest) | `agentinstall, agentout, logx, nb, platform, version` |
| `internal/nb` | Minimal notebook model (parse/marshal, cell selectors) | `nb.go`, `selector.go`, `doc.go` | 2 | — (leaf) |
| `internal/nbparams` | Papermill-style parameter injection for `run` | `nbparams.go` | 1 | `nb` |
| `internal/platform` | OS paths, TTY detection, Termux DNS/CA shim, atomic writes | `platform.go`, `atomicwrite.go` (+ unix/windows variants) | 2 | — (leaf; see A2 on the `netfix` path) |
| `internal/render` | Terminal-safe rendering of untrusted output (markdown/image/sanitise) | `output.go`, `markdown.go`, `image.go`, `sanitize.go`, `doc.go` | 5 | `platform` |
| `internal/repl` | Interactive/piped REPL front end | `tty.go`, `piped.go`, `output.go`, `highlight.go`, `sanitize.go`, `types.go`, `doc.go` | 7 | `logx, platform, render` |
| `internal/runtime` | Jupyter kernel client (WS/REST, accumulator, journal) | `runtime.go`, `kernel.go`, `ws.go`, `rest.go`, `message.go`, `frame.go`, `accumulator.go`, `api.go`, `journal.go`, `errors.go`, `doc.go` | 12 | `logx` |
| `internal/sshx` | SSH-over-WebSocket transport, keys, host-key pinning, proxy mode | 16 files (`runner.go`, `session.go`, `wire.go`, `keys.go`, `hostkey.go`, `config.go`, `command.go`, `terminal.go`, `proxy.go`, …) | 13 | `logx, platform, version` |
| `internal/state` | `sessions.json`/`settings.json` persistence (lock+atomic write), schema migration | `state.go`, `schema.go` | 6 | `logx, platform` |
| `internal/testutil/fakecolab` | In-process TLS fake of Colab control plane | `fakecolab.go`, `doc.go` | 2 xtest (0 own tests) | — |
| `internal/testutil/fakekernel` | In-process HTTPS+WS fake kernel | `fakekernel.go`, `doc.go` | 0 | — |
| `internal/testutil/fakesshd` | In-process fake SSH-over-WS endpoint | `fakesshd.go`, `doc.go` | 1 xtest | — |
| `internal/trace` | Redacted wire recorder (NDJSON), headers/query values dropped | `trace.go` | 2 | — (leaf, stdlib only) |
| `internal/update` | Throttled update check + signed (sigstore) self-update | `check.go`, `install.go`, `verify.go`, `verify_local.go`, `trust.go`, `http.go`, `version.go`, `sbom.go`, `errors.go`, `doc.go` | 12 | `logx` |
| `internal/version` | `Number = "0.6.0"`, `Upstream = "0.8.x+HEAD"` (`version.go:7,14`) | `version.go` | 1 | — (leaf) |
| `internal/vmstat` | Kernel-side snippets for VM inspection commands | `vmstat.go`, `doc.go` | 2 | — (leaf) |

Key exported surfaces (sampled, **verified** by regex over non-test files):
`app.Deps/New/ResolveSession/SyncSessions`; `colabapi.Client/New/Assign/List/StatusError`;
`runtime.Runtime/Attach/ExecOptions`; `contents.Client/New/Read/Upload…`;
`sshx.New/Config/Runner`; `state.Store/NewStore/Put/Get/List`, `state.SettingsStore/Load/Save`;
`auth.Provider/New/AuthProvider/ScopeMode`; `logx.Secret/Redact/Setup`;
`mcpserver.NewServer/Serve/ServeFlags/RunServe/NewRunner`;
`update.Check/MaybeCheck/VerifyAndInstall`; `platform.ConfigDir/SessionsPath/SettingsPath/InstallNetFix`;
`account.Registry/New/Ensure`.

## 2. CLI command inventory

Registration is centralised in `internal/cli/register.go:7-40` —
31 calls to `register*`/`Register*` helpers (lines 8–39). Verified live
with `go run ./cmd/golab --help` (see §5/§7): **57 visible top-level
commands + 5 hidden top-level = 62 top-level nodes; 16 subcommands;
78 invocable command nodes in total**, plus 1 alias.

Registration chain notes (**verified**):

- `registerVMCommands` (`vm_commands.go:438`) is **not** in
  `register.go`; it is called from `registerExtraUtilityCommands`
  (`utility_extra.go:299`). The Tier-2 VM commands are therefore live.
- `RegisterTier3Commands` (`tier3_register.go:15`) adds `jobs`, `logs`,
  `wait` if absent and wraps `run` (`--detach/--ttl`, lines 47–99) and
  `sync` (`--watch`, lines 102–111) without editing their files.
- `RegisterTier1Commands` (`tier1_register.go:8-11`) adds `cost`, `reap`.
- Cobra's built-in help is hidden (`root.go:186`); a custom `help`
  command is registered instead (`utility.go:233`). `help` counts in
  the 57 visible.

| # | Command (path) | Defined at | Notes |
|---|---|---|---|
| 1 | `new` | `session.go:173` | session creation |
| 2 | `sessions` | `session.go:349` | list sessions |
| 3 | `status` | `session.go:514` | no-TTL annotation |
| 4 | `stop` | `session.go:720` | no-TTL annotation |
| 5 | `restart-kernel` | `session.go:818` | |
| 6 | `exec` | `execution.go:346` | |
| 7 | `repl` | `execution.go:714` | interactive TTY (human-only live) |
| 8 | `run` | `run.go:261` | `SetInterspersed(false)` at `run.go:697` |
| 9 | `resume` | `resume.go:26` | no-TTL annotation |
| 10 | `ls` | `files.go:46` | |
| 11 | `rm` | `files.go:97` | |
| 12 | `upload` | `files.go:126` | |
| 13 | `download` | `files.go:190` | |
| 14 | `edit` | `files.go:312` | uses `$VISUAL`/`$EDITOR` (`files.go:292,295`) |
| 15 | `usage` | `usage.go:11` | |
| 16 | `url` | `utility.go:29` | no-TTL annotation |
| 17 | `log` | `utility.go:68` | session history; no-TTL annotation |
| 18 | `version` | `utility.go:222` | no-TTL annotation |
| 19 | `help [COMMAND...]` | `utility.go:235` | custom help; no-TTL annotation |
| 20 | `completion bash\|zsh\|fish\|powershell` | `utility.go:276` | |
| 21 | `ssh [-- CMD...]` | `ssh.go:216` | `SetInterspersed(false)` at `ssh.go:312`; hidden flag `--colab-internal-mode` (`ssh.go:310`) |
| 22 | `auth` | `automation.go:209` | **hidden** (`automation.go:211`); VM-side Google Auth (third credential plane) |
| 23 | `drivemount [PATH]` | `automation.go:525` | |
| 24 | `install [PKGS...]` | `automation.go:155` | |
| 25 | `update` | `update.go:102` | no-TTL annotation |
| 26 | `mcp` | `mcp.go:24` | embedded MCP server; no-TTL annotation (`mcp.go:38`) |
| 27 | `pay` | `utility_extra.go:43` | no-TTL annotation |
| 28 | `whoami` | `utility_extra.go:204` | **hidden** (`utility_extra.go:207`) |
| 29 | `test-public-api` | `utility_extra.go:249` | **hidden** (`utility_extra.go:251`) |
| 30 | `readme` | `utility_extra.go:294` (via `printResourceCommand`, `:222`) | embedded `resources/README.md` |
| 31 | `README` | `utility_extra.go:295` | **hidden** (uppercase alias of 30) |
| 32 | `skill` | `utility_extra.go:296` | embedded `resources/SKILL.md` |
| 33 | `SKILL` | `utility_extra.go:297` | **hidden** (uppercase alias of 32) |
| 34 | `ps` (alias `top`) | `vm_commands.go:30-31` | only cobra `Aliases:` in the tree |
| 35 | `cat REMOTE` | `vm_commands.go:91` | |
| 36 | `tail REMOTE` | `vm_commands.go:131` | |
| 37 | `grep PATTERN PATH` | `vm_commands.go:231` | |
| 38 | `du PATH` | `vm_commands.go:275` | |
| 39 | `find NAME` | `vm_commands.go:317` | |
| 40 | `fetch URL [DEST]` | `vm_commands.go:355` | |
| 41 | `logout` | `logout.go:32` | |
| 42 | `doctor` | `doctor.go:31` | no-TTL annotation |
| 43 | `audit` | `audit.go:22` | no-TTL annotation |
| 44 | `budget` | `budget.go:26` | no-TTL annotation |
| 45 | `bundle` + `record` (`bundle.go:37`), `verify MANIFEST` (`bundle.go:97`) | `bundle.go:21` | 2 subcommands |
| 46 | `agentout [text ...]` | `agentout.go:18` | |
| 47 | `sync LOCAL REMOTE` | `sync.go:85` | `--watch` added by tier3 |
| 48 | `env` + `freeze` | `env.go:34,45` | 1 subcommand |
| 49 | `attach` | `attach.go:270` | |
| 50 | `jobs` | `detach.go:231` | added by tier3; no-TTL annotation |
| 51 | `logs ID` | `detach.go:353` | added by tier3; no-TTL annotation |
| 52 | `wait` | `wait.go:151` | added by tier3 |
| 53 | `trace -- <command> [args]` | `trace.go:18` | `SetInterspersed(false)` at `trace.go:73`; no-TTL annotation |
| 54 | `compat` + `report` (`compat.go:33`), `refresh` (`compat.go:91`) | `compat.go:25` | 2 subcommands; no-TTL annotation |
| 55 | `state` + `migrate` | `state.go:16,23` | 1 subcommand; no-TTL annotation |
| 56 | `cost` | `cost.go:53` | added by tier1 |
| 57 | `reap` | `reap.go:69` | added by tier1 |
| 58 | `config` + `get` (`config.go:211`), `set` (`:217`), `unset` (`:223`), `list` (`:229`), `path` (`:235`) | `config.go:203` | 5 subcommands |
| 59 | `init` | `init.go:71` | scaffolds `golab.yaml`/`.golabignore` |
| 60 | `use NAME` | `use.go:19` | sets default session (≠ `account use`) |
| 61 | `account` + `add NAME` (`account.go:194`), `list` (`:247`), `use NAME` (`:290`), `remove NAME` (`:349`), `show [NAME]` (`:422`) | `account.go:182` | 5 subcommands |
| 62 | `init-gcp-project` | `init_gcp.go:50` | no-TTL annotation |

Subcommands total: bundle 2 + env 1 + compat 2 + state 1 + config 5 +
account 5 = **16**. 62 + 16 = **78 nodes**.

Interspersed flag parsing disabled (**verified**, three sites):
`run` (`run.go:697`), `ssh` (`ssh.go:312`), and `trace`
(`trace.go:73` — AGENTS.md names only run/ssh; see A8).

CLI files with no command constructor are helpers, not orphaned
commands (**verified** by constructor census): `doc.go` (package doc),
`errors.go` (exit-code mapping), `explain.go` (`--explain` plans),
`helpers.go`, `params.go` (inline notebook params),
`secrets.go` (`--secret`/`--env-file` resolution), `maxcu.go`
(run/exec CU ceiling), `ttl.go` (session expiry), `vm_helpers.go`,
`waitcapacity.go`, `watch.go` (`watchLoop`, used at `session.go:597`,
`utility.go:167`), `sync_watch.go` (`syncWatch`, used at
`tier3_register.go:107`). Every `*Command()` constructor found has a
registration path; no registered command lacks a definition, and no
definition lacks registration (constructor reference census, §7).

Persistent (global) flags on root (`root.go:192-214`): `-c/--client-oauth-config`,
`--config`, `--logtostderr`, `--auth`, `--scopes`, `--public-api`,
`--no-public-api`, `--output`, `--explain`, `--yes`, `--budget-profile`,
`--account`. There is deliberately no `--debug` flag (`root.go:215-216`);
debugging is `COLAB_DEBUG=1`.

## 3. MCP server surface

Entry points: `golab mcp` (`internal/cli/mcp.go:20-69`, cobra flags
`--transport stdio|http`, `--addr 127.0.0.1:8080`, `--golab-bin`,
`--auth-token`, `--allow-interfaces`), the argv0 dispatch
(`mcp.go:82-89`), and the `cmd/golab-mcp` shim — all converge on
`mcpserver.RunServe`/`ServeFlags` (`serve_flags.go:122,181`).
Tools invoke the `golab` binary as a short-lived subprocess with
argv-only arguments (`runner.go:31-41`); the server never imports
`internal/cli` and is not a daemon beyond the serving process itself.

Counts (**verified**, §5 commands):

| Surface | Count | Evidence |
|---|---|---|
| Tools via `register(s, r, …)` in `tools.go` | 40 | `tools.go:438-947` |
| Tools via `registerDirect` in `tools.go` | 2 (`colab_install_mcp`, `colab_install_skills`) | `tools.go:961,981` |
| Notebook tools in `nbtools.go` | 4 (`colab_nb_list_cells`, `colab_nb_read_cell`, `colab_nb_edit_cell`, `colab_nb_insert_cell`) | `nbtools.go:114-180` |
| **Total tools** | **46** | 40+2+4; matches the single-source guard `tool_count_test.go` and `docs-site/_data/mcp-tools.yml` (46 `  - name:` items; groups “Read-only (22)” + “Confirm-gated (24)”) |
| Resources (`AddResource`) | 2 (`golab://docs/skill`, `golab://docs/usage`) | `mcpserver.go:189,199` |
| Resource templates | 2 (`golab://session/{name}/status`, `golab://jobs/{id}/log`) | `mcpserver.go:213,231` |
| Prompts | 3 (`colab_debug_cuda_oom`, `colab_safe_gpu_experiment`, `colab_security_audit`) | `mcpserver.go:104-145` (specs table) |
| HTTP routes | `/mcp`, `/healthz`, `/` → 404 hint | `mcpserver.go:312-330` (`NewHTTPHandler`) |

Tool names (46): colab_sessions, colab_status, colab_usage, colab_cost,
colab_ps, colab_cat, colab_tail, colab_grep, colab_du, colab_find,
colab_logs, colab_wait, colab_jobs, colab_doctor, colab_compat, colab_ls,
colab_budget, colab_audit, colab_state, colab_log, colab_bundle_verify,
colab_reap, colab_new, colab_exec, colab_run, colab_stop, colab_fetch,
colab_resume, colab_upload, colab_download, colab_rm,
colab_restart_kernel, colab_env_freeze, colab_attach, colab_sync,
colab_install, colab_drivemount, colab_detach, colab_bundle_record,
colab_update, colab_install_mcp, colab_install_skills,
colab_nb_list_cells, colab_nb_read_cell, colab_nb_edit_cell,
colab_nb_insert_cell. (40 subprocess + 6 local-only, per
`.agents/skills/colab-mcp/SKILL.md:11`.)

Drift (**verified**): `docs/FAQ.md:177` still claims “42 tools: 20
read-only and 22 confirm-gated” — the pre-0.6.0 surface. Historical
42-tool mentions in `docs/MIGRATION.md`/`docs/CONFORMANCE.md:306` are
version-history narrative and are not current-state claims. See A4.

## 4. Config, state and environment surfaces

### 4.1 On-disk state

Config dir resolution (`internal/platform/platform.go:26-41`):
`$COLAB_CONFIG_DIR` → `%APPDATA%/colab-cli` (Windows) →
`~/.config/colab-cli` (all other OSes, including macOS — deliberate
Python-parity). Under it:

| File | Owner-code entry points | Notes |
|---|---|---|
| `sessions.json` | `platform.SessionsPath` (`platform.go:54`, honours `$COLAB_SESSIONS_FILE`); `state.NewStore`/`Store.Put/Get/List/Delete` (`state.go:122-213`); schema versioning+migration `state/schema.go` (`Store.Migrate:161`, `ErrNewerSchema:28`) | Locked (flock), temp+fsync+rename via `writeJSONWithDirSync` (`state.go:428`). Default account only. |
| `sessions_<name>.json` | `account.SessionsFileName` (`account/names.go:54-58`); derived in `app.New` (`app.go:166-168`) | Named accounts only; `--config`/`$COLAB_SESSIONS_FILE` still win. |
| `settings.json` | `platform.SettingsPath` (`platform.go:44`); `state.NewSettingsStore`/`Load`/`Save` (`state.go:234,265,302`); `state.DefaultSettings` (`state.go:111`) | Fields (`state.go:89-100`): `update_url`, `last_check`, `enable_update_check` (default true), `latest_version`, `use_public_api` (default false), `public/tunnel_api_supported` (tri-state), `default_session`. |
| `settings_<name>.json` | `account.SettingsFileName` (`account/names.go:64-68`); `app.go:177-180` | Per-account isolation (H-07). |
| `accounts.json` | `account.FileName` (`account.go:32`); `account.New/Ensure` (`account.go:86,132`) via `app.New:141-147` | Versioned profile registry; legacy install adopted as `default`. |
| `history/<session>.jsonl` | `platform.HistoryDir` (`platform.go:66`); `history.NewAt` (`logger.go`), per-account via `account.HistoryDirFor` (`app.go:237`) | JSONL event log. |
| Token files / keyring | `auth/tokenstore.go` (0600 fallback, `platform.WriteFileAtomic` at `:299`); per-account names via `account.TokenFileName/KeyringUser` (`names.go:36-48`) | OAuth2/ADC; never in argv/logs. |
| Detached-run manifest | `detach.ManifestPath/LoadManifest/SaveManifest` (`detach.go:335` write site) | Credential-free local index (ADR-001). |
| CU samples, bundle manifests, lockfiles, REPL history, known-hosts | `cost/cost.go:97`; `bundle/bundle.go:298`; `cli/env.go:97`; `repl/tty.go:569`; `sshx/hostkey.go:246` | All temp+rename or `WriteFileAtomic` (0600) patterns. |

Invariant spot-check (**verified**): all `sessions.json`/`settings.json`
writes go through `internal/state` (the only `os.WriteFile`-class writes
to those paths are inside `state.go`/`platform`). Other packages’
atomic writes target their own artefacts, not session/settings state.

`golab config` keys (`internal/cli/config.go:86-107`): `use_public_api`,
`enable_update_check`, `update_url` (default
`https://api.github.com/repos/20Youssef10/golab/releases/latest`,
`state.go:112`), `public_api_supported`, `tunnel_api_supported`,
`default_session`; alias `update_check` → `enable_update_check`
(`config.go:110`). Subcommands `get/set/unset/list/path`.

### 4.2 Environment variables (production, non-test code)

| Variable | Default | Effect | Evidence |
|---|---|---|---|
| `COLAB_AUTH` | `oauth2` | `--auth` provider | `root.go:75`; `auth.DefaultAuthProvider` (`auth.go:31`) |
| `COLAB_SCOPES` | `full` | `--scopes` OAuth scope mode | `root.go:76`; `auth/scopes.go:57` |
| `COLAB_CLI_PUBLIC_API` | false | Public vs tunnel API | `root.go:77` (`parseBoolEnv`: 1/true/yes/on) |
| `COLAB_DEBUG` | false | debug logging; **no** `--debug` flag | `root.go:78,215` |
| `COLAB_OUTPUT` | `text` | `--output` format (text/json/ndjson) | `root.go:79` |
| `COLAB_ASSUME_YES` | false | confirmations without TTY | `root.go:80`; rechecked `explain.go:31` |
| `GOLAB_BUDGET_PROFILE` | `default` | named budget profile | `root.go:81`; `budget.go:144` |
| `GOLAB_ACCOUNT` | `` (persisted active) | account selection | `root.go:82`; const `app/session_default.go:15` |
| `GOLAB_SESSION` | `` | default session (precedence: `-s` > env > settings `default_session` > unique-session rule) | `session_default.go:11,24-39`; `app.go:441-448` |
| `COLAB_CONFIG_DIR` | unset (see §4.1) | config directory override | `platform.go:27` |
| `COLAB_SESSIONS_FILE` | unset | sessions file override (set from `--config`) | `platform.go:55`; `app.go:166` |
| `GOLAB_BUDGET_FILE` | `golab.yaml` | budget profile file path | `budget.go:119-122` |
| `GOLAB_TRACE` | unset = tracing off | wire-trace NDJSON path | `trace/trace.go:37,47`; consumed `app.go:188-191` |
| `GOLAB_TRACE_UNSAFE_BODIES` | false (1/true/yes/on) | include redacted bodies in trace | `trace.go:38,48` |
| `COLAB_CLI_REQUEST_TIMEOUT` | 60 s, clamped [1 s, 24 h] | per-request timeout (seconds, float) | `colabapi/env.go:34` |
| `COLAB_CLI_ASSIGN_RETRIES` | 3, clamped [0,10] | assign retries | `colabapi/env.go:60` |
| `COLAB_CLI_RETRY_BACKOFF` | 10 s, clamped [0, 5 min] | retry backoff | `colabapi/env.go:81` |
| `GOLAB_MCP_AUTH_TOKEN` | `` | HTTP bearer token fallback for `--auth-token` | `mcpserver/serve_flags.go:115` |
| `GOLAB_LIVE_PROBES` (+ `LIVE_E2E_ENABLED`) | unset = off | doctor live probes need `=1` **and** `LIVE_E2E_ENABLED≠false` | `doctor/doctor.go:80-82` |
| `GOOGLE_CLOUD_QUOTA_PROJECT`, `GOOGLE_APPLICATION_CREDENTIALS` | — | doctor prerequisite signals only; values never copied into reports | `doctor.go:91-92` |
| Dynamic `--secret NAME` | — | `os.LookupEnv(NAME)` then OS keyring — name is user-supplied, not a fixed variable | `cli/secrets.go:218` |

Test-only variables (gated or test-harness only): `COLAB_TEST_TTY`,
`COLAB_TEST_STDIN_TTY` (honoured only when a `test.v` flag exists,
`platform.go:127-131`), `COLAB_TEST_NO_SIGNALS=1` (`cli/ssh.go:73`),
`COLAB_TEST_AGENT=0` (`sshx/keys.go:403`). Generic OS variables also
read: `APPDATA`, `XDG_CACHE_HOME`, `TMPDIR`, `PREFIX`, `TERMUX_VERSION`,
`SSL_CERT_FILE` (set-if-missing by the Termux shim, `platform.go:157`),
`NO_COLOR`, `VISUAL`/`EDITOR`, `SSH_AUTH_SOCK`. Marker strings such as
`__GOLAB_VMSTAT_BEGIN__` (`vmstat.go:16`) and `__GOLAB_ENV_FREEZE__`
(`envlock.go:27`) are kernel-probe sentinels, **not** environment
variables. Names seen only in tests/comments (`GOLAB_LOG`,
`GOLAB_FAKE`, `GOLAB_MODE`, `GOLAB_MCP_TEST_STDIO`, …) are not read by
production code (**verified** by non-test grep).

### 4.3 Scripts, testdata, packaging, docs-site

- **`scripts/`** (10 `.sh` + 1 `.py` tracked, plus one tracked `.pyc` — A5):
  CI/release gates and harnesses — `check-redaction.sh` (secret/TLS
  floor over the whole tree), `check-paths.sh` (`path` vs `filepath`),
  `coverage-gate.sh` (per-package floors, `COVERAGE_MIN`),
  `goleak-check.sh` (goleak wiring in 8 TestMains), `cross-smoke.sh`
  (artifact magic + host binary run), `golden.sh` (L3 fixtures,
  §6 A3), `differential.sh` (L4 Python-vs-Go, skeleton-gated),
  `live-capture.sh` (human-only, GET-only TLS-keylog capture),
  `live-sweeper.sh` (orphan reaper, dry-run unless `APPLY=1`),
  `make-skills-archive.sh` (flat skills tarball for signed releases),
  `update-packaging.py` (post-release pinning of brew/scoop/winget/nfpm
  digests from published `checksums.txt`).
- **`testdata/`** (38 tracked files): `wire/` is README + `.gitkeep`
  only — **zero** captured fixtures (**verified**); `golden/` holds
  **8 scenarios × {cmd,stdout,stderr,exit}** (audit-local, compat-report,
  doctor-config, help-version, readme, skill, state-report, version) +
  README + `.gitkeep` = 34 files; `compat/` holds `upstream-cli.py`
  (parsed by `compat refresh` tests) and `upstream.json`, a
  byte-identical mirror of the embedded `internal/compat/upstream.json`
  (same md5 — A9).
- **`packaging/`** (6 files): winget manifests
  (`20Youssef10.golab{,.installer,.locale.en-US}.yaml`), Scoop
  (`golab.json`), Homebrew (`golab.rb`), nfpm (`nfpm.yaml`). Role:
  pin the **published, signed** release digests. Headers still narrate
  v0.5.0 checksums while `PackageVersion`/Scoop `version` say 0.6.0
  (e.g. `packaging/golab.json` `_comment`, `golab.rb` header) — stale
  narration, flagged for workstream 6 (hashes not re-verified here).
- **`docs-site/`** (26 tracked files): a small stdlib+markdown/yaml
  static generator (`generate.py`) + curated `pages/*.md` (17 pages) +
  `_data/{nav,commands,mcp-tools}.yml` + assets; built by
  `.github/workflows/docs.yml` to `_site/` (gitignored). Its
  `commands.yml`/`nav.yml` still say 55 top-level commands (A4).
- **`docs/`**: 28 tracked Markdown files at `docs/` root (specs 01–10,
  ADRs, prior AUDIT-00…05 round, CONFORMANCE/USAGE/FAQ/MIGRATION/
  RELEASING/INSTALL-TERMUX, INDEX, gap-report) + this audit round under
  `docs/audit/2026-12-09/`. No dead tree found; prior audits are
  explicitly historical.

## 5. Reproduced counts (command → result at HEAD `3d9b024`)

| Quantity | Command | Result |
|---|---|---|
| Tracked files | `git ls-files \| wc -l` | 518 |
| Go files (tracked) | `git ls-files '*.go' \| wc -l` | 358 |
| Test files | `git ls-files '*_test.go' \| wc -l` | 187 |
| Go LOC | `git ls-files '*.go' \| xargs wc -l \| tail -1` | 79,557 |
| Markdown files | `git ls-files '*.md' \| wc -l` | 75 |
| Packages | `go list ./... \| wc -l` | 37 (2 cmd + 35 internal incl. 3 fakes) |
| Internal packages | `go list ./internal/...` | 35 |
| `Test*` functions | `grep -Rh '^func Test' --include='*_test.go' internal/ cmd/ \| wc -l` | 1,108 (incl. 7 `TestMain`) |
| `Fuzz*` functions | `grep -Rh '^func Fuzz' … \| wc -l` | 3 |
| Top-level commands (visible) | `go run ./cmd/golab --help` → Available Commands | 57 |
| MCP tools | `grep -c 'register(s, r' internal/mcpserver/tools.go` + `grep -c 'registerDirect(s' …` + nbtools | 40 + 2 + 4 = 46 |
| MCP tools (site YAML) | `grep -c '  - name: ' docs-site/_data/mcp-tools.yml` | 46 |
| MCP resources/templates/prompts | `grep -c 'AddResource(' / 'AddResourceTemplate' internal/mcpserver/mcpserver.go` | 2 / 2 (+3 prompt specs) |
| Golden scenarios | `ls testdata/golden` (dirs with `cmd`) | 8 |
| Wire fixtures | `git ls-files testdata/wire` | 2 (README + .gitkeep), 0 fixtures |
| Version | `internal/version/version.go:7` | `0.6.0` |

## 6. Anomalies (severity-tagged; file:line evidence)

No **P0** and no **P1** anomalies were found within this workstream’s
map scope; boundary rules (only-`cmd/golab`-imports-`cli`,
protocol-packages-clean) verified clean. Items below are doc/repo drift
and duplicated surfaces for the orchestrator to backlog.

- **P2 · A1 — `AGENTS.md:29` is stale on golden fixtures.** It claims
  `testdata/golden/` contains “only READMEs — zero fixtures”; HEAD has
  8 checked-in scenarios (32 fixture files, §4.3). The wire directory
  claim remains true. (`testdata/golden/README.md:3` correctly says
  “eight scenarios checked in”.)
- **P2 · A2 — `internal/platform/netfix` does not exist.** `AGENTS.md:36`
  and `docs/INSTALL-TERMUX.md:113` name that path as the Termux shim’s
  home; there is no such package in `go list ./...`. The shim is
  `installNetFix` + `netFixOnce` inside `internal/platform/platform.go:147-189`.
- **P2 · A3 — `DELTAS.yaml` referenced but absent.** `AGENTS.md:30`
  instructs recording golden divergences in `DELTAS.yaml`; `find . -name 'DELTAS*'`
  finds none and `scripts/golden.sh` never reads one. Either the file
  or the instruction is vestigial.
- **P2 · A4 — User-facing counts lag the code.** (a) `docs-site/_data/commands.yml:2`
  “55 top-level commands” (generated 2026-11-28) and `docs-site/_data/nav.yml:11`
  “Commands map (55)” vs **57 visible** at HEAD — missing exactly
  `mcp` and `init-gcp-project` (verified by diffing the YAML names
  against `golab --help`); `docs-site/pages/commands.md` area table
  likewise omits both. (b) `docs/FAQ.md:177` “42 tools” vs **46** in code.
- **P2 · A5 — Tracked bytecode.** `scripts/__pycache__/update-packaging.cpython-312.pyc`
  is tracked (`git ls-files`) and `.gitignore` has no `__pycache__`/`*.pyc`
  rule. Low risk (run-as-script ignores `__pycache__`), but compiled
  artefacts should not be in git.
- **P2 · A6 — `docs/CONFORMANCE.md` scale counts stale** (already
  flagged by the orchestrator): `:40,51-52` claim 664 `Test*`/`Fuzz*`
  in 103 files across 23 packages (25 total); HEAD recomputes to
  1,108 `Test*` + 3 `Fuzz*` in 187 files across 37 packages (§5).
  Its MCP claim (46 tools, `:16`) is current.
- **info · A7 — Duplicated “one binary” surfaces.** Source has two
  binaries and three MCP entry paths (`golab mcp`, argv0 dispatch,
  `cmd/golab-mcp` shim) all converging on `mcpserver.RunServe`
  (`serve_flags.go:122`). Deliberate and documented in-code
  (`cmd/golab-mcp/main.go:3-8`), but `AGENTS.md:3` “one static binary”
  is only true of release archives.
- **info · A8 — `trace` also disables interspersed parsing**
  (`trace.go:73`), beyond the `run`/`ssh` pair named in `AGENTS.md:42`.
  The AGENTS sentence is incomplete, not wrong.
- **info · A9 — Duplicated snapshot/skill surfaces.** `upstream.json`
  exists byte-identically at `internal/compat/` (embedded,
  `compat.go:34`) and `testdata/compat/` (read by `compat_test.go:68`).
  Skill text exists in four places: `.agents/skills/` ≡
  `internal/agentinstall/skills/` (byte-identical, md5-verified for
  both SKILL.md files), plus near-identical short embeds at
  `internal/cli/resources/SKILL.md` (34 lines) and
  `internal/mcpserver/docs/SKILL.md` (38 lines, adds the 46-tools
  paragraph). Only the first pair + mcpserver/docs/tool counts are
  guarded by `tool_count_test.go`; `cli/resources/` has no count claim.
- **info · A10 — Name collisions worth a docs note.** Top-level `use`
  (default session, `use.go:19`) vs `account use` (active account,
  `account.go:290`); `log` (session history, `utility.go:68`) vs
  `logs` (detached-run log, `detach.go:353`). Both pairs are live and
  distinct (**verified** in help output).
- **info · A11 — Exported-but-internally-used helper.**
  `vmstat.ExtractJSON` (`vmstat.go:378`) has no caller outside its own
  file (`vmstat.go:420`) and no test reference — exported surface
  without an external consumer. Not dead code (used internally).
- **info · A12 — Fakes have uneven own-test coverage.** `fakekernel`
  has 0 test files of its own (exercised via consumers’ tests);
  `fakecolab` 2 xtests, `fakesshd` 1 xtest. Test-file totals per
  package are in §1; `fakekernel` is imported by 16 test files
  (grep), so it is well covered indirectly.

## 7. Commands run (all read-only; no `make check`, no test suite)

```text
git rev-parse --short HEAD; git status --porcelain=v1 -b
git ls-files | wc -l   (+ '*.go', '*_test.go', '*.md' variants; wc -l LOC)
find . -name '*.go' -not -path './.git/*' | wc -l
ls internal/cli/*.go (census); grep -Rn '^func [Rr]egister' internal/cli/*.go
grep -Rn 'Use:' / 'AddCommand' / 'Aliases' / 'Hidden' / 'DisableFlagParsing|SetInterspersed' internal/cli/*.go
grep -Rn 'registerVMCommands|ExecuteWithArgv0' --include='*.go' .
go list ./... | wc -l
go list -f '{{.ImportPath}}|{{join .Imports ","}}' ./...   (dependency edges)
go list -f '{{.ImportPath}} {{len .GoFiles}} {{len .TestGoFiles}} {{len .XTestGoFiles}}' ./...
go list -test -f '{{.ImportPath}}|{{join .TestImports ","}}|{{join .XTestImports ","}}' ./...  (fake usage; truncated in output)
COLAB_CONFIG_DIR=/tmp/opencode/w1-cfg go run ./cmd/golab --help        (top-level inventory, exit 0)
COLAB_CONFIG_DIR=/tmp/opencode/w1-cfg go run ./cmd/golab <parent> --help (account/bundle/compat/config/env/state/audit/doctor/budget)
grep -RhoE '(COLAB_[A-Z0-9_]+|GOLAB_[A-Z0-9_]+)' --include='*.go' internal/ cmd/ | sort | uniq -c
grep -RnE 'os\.Getenv\(|os\.LookupEnv\(' --include='*.go' internal/ cmd/ | grep -v _test
grep -Rn 'golab/internal/cli|golab/internal/app' --include='*.go' .     (boundary checks)
grep -Rn 'sessions\.json|settings\.json' + WriteFile/CreateTemp/Rename sweep (state-write invariant)
grep -c 'register(s, r' / 'registerDirect(s' / 'Name:' internal/mcpserver/{tools,nbtools}.go
grep -c '  - name: ' docs-site/_data/mcp-tools.yml;  python3 YAML-vs-help name diff
grep -Rh '^func Test|^func Fuzz|^func TestMain' --include='*_test.go' internal/ cmd/ | wc -l
md5sum (skill mirrors; upstream.json pair);  find . -name 'DELTAS*'
git ls-files scripts/ packaging/ testdata/ docs-site/ .github/workflows/ ;  git check-ignore
head/cat of: register.go, root.go, mcp.go, app.go, platform.go, state.go, config.go,
  serve_flags.go, runner.go, trace.go (cli+internal), colabapi/env.go, version.go,
  scripts/*.sh|*.py headers, packaging/* headers, testdata READMEs
```

Notes: `go run … --help` was used only for `--help` (cobra bypasses
`PersistentPreRunE`, so no `app.New`, no credentials, no network, no
allocation; `COLAB_CONFIG_DIR` pointed at a scratch dir under
`/tmp/opencode/`). No live probe, OAuth flow, or billable action was
performed. The only file written by this workstream is this report;
parallel audit reports under `docs/audit/2026-12-09/` (e.g. `05-…`)
appearing during the run belong to other workstreams.
