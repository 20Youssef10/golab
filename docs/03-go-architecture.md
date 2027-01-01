# 03 · Go Architecture & Decision Records

> **Implementation status — 2026-11-26 (v0.2.0).** The canonical module path is
> `github.com/20Youssef10/golab` (binary `golab`, Go 1.27.5, `CGO_ENABLED=0`),
> enabling `go install github.com/20Youssef10/golab/cmd/golab@latest`; the
> `github.com/<owner>/colab-go` placeholder in ADR-001 (§9) is historical.
> **ADR-014 is now fully implemented:** GoReleaser (`.goreleaser.yaml`) builds
> the CGO-free Tier-1 archives, SHA-256 checksums and a GitHub Release for
> `20Youssef10/golab`; `release.yml` adds cosign keyless signatures and a
> signed SBOM per archive. `internal/update` performs real sigstore
> verification via `sigstore-go/pkg/verify` (Fulcio CA-chain, Rekor proof/SET,
> certificate-time checks, pinned OIDC identity, in-toto digest binding) and
> **requires** the signed `*.sbom.sigstore.json` attestation (`ErrMissingSBOM`);
> see the ADR-014 note in §9. New Go-only packages since the skeleton:
> `internal/doctor`, `internal/auditsec`, `internal/budget`, `internal/bundle`
> and `internal/agentout`, exposed as `doctor`, `audit`, `budget`, `bundle`,
> `agentout` (plus `sync` and `logout`) from `internal/cli/register.go`.
> Live release verification and live VM e2e remain human-gated
> ([AUDIT-INDEX.md](AUDIT-INDEX.md) §5).

## 1. Goals and non-goals

**Goals**
1. **Drop-in parity** with `colab` 0.8.x for every non-removed command, flag, exit code and on-disk file (users switch without re-login or losing sessions).
2. **One static binary per OS/arch**: no Python, no `ssh`, no `ssh-keygen`, no keyring daemon required.
3. **First-class Windows and Termux**, the two platforms upstream cannot support.
4. **Fix the defects in doc 01 §10** rather than porting them.
5. Make the protocol layer reusable (`internal/` first, promotable to `pkg/` later).

**Non-goals (v1):** a GUI; Colab Enterprise/Vertex; porting `console`; a daemon/keep-alive; re-implementing Google's server behaviour; supporting other notebook backends.

## 2. Repository layout

```text
golab/
├── cmd/golab/main.go              # entry point: calls cli.ExecuteWithArgv0 (internal/cli/mcp.go; cli.Execute in root.go is the argv0-less form)
├── internal/
│   ├── cli/                       # cobra commands (one file per command); register.go is the single registration point
│   ├── app/                       # composition root: Deps{Auth,Colab,State,History,Render,Clock,…}
│   ├── auth/                      # providers (adc, oauth2), scopes, tokenstore (keyring|file)
│   ├── colabapi/                  # /tun/m/* + Public API client: assign, unassign, list, ccu, credprop; XSSI; retry
│   ├── runtime/                   # Jupyter REST+WS client, execute, outputs, stdin, colab_request
│   ├── contents/                  # Contents API (chunked)
│   ├── sshx/                      # WS net.Conn, embedded ssh client, proxy bridge, key resolution
│   ├── state/                     # sessions.json, settings.json: lock + atomic write + migration
│   ├── history/                   # JSONL logger + exporters (ipynb|md|txt|jsonl)
│   ├── nb/                        # minimal nbformat v4(.5) read/write
│   ├── render/                    # ANSI, markdown, html→md, kitty images, TTY/NO_COLOR logic
│   ├── repl/                      # interface + implementation
│   ├── platform/                  # paths, termux/android detect, netfix, perms, browser, tty, signals
│   ├── update/                    # version check, signed self-update (sigstore-go)
│   ├── version/                   # Number = release semver (internal/version), Upstream = "0.8.x+HEAD", ClientAgent()
│   ├── logx/                      # slog setup, redaction, rotation
│   ├── doctor/ auditsec/ budget/ bundle/ agentout/   # Go-only commands
│   └── testutil/                  # fakecolab, fakekernel, fakesshd
├── testdata/wire/README.md        # capture target only — wire fixtures are captured from the official Python CLI by a human (scripts/live-capture.sh); none checked in yet
├── testdata/golden/               # eight checked-in golden scenarios (32 fixture files, since v0.5.0; scripts/golden.sh)
├── scripts/                       # golden.sh, differential.sh, live-capture.sh, live-sweeper.sh, coverage-gate.sh, …
├── docs/                          # this pack
├── .goreleaser.yaml
└── .github/workflows/
    ├── ci.yml
    ├── docker.yml
    ├── docs.yml
    ├── fuzz-nightly.yml
    ├── live-e2e.yml
    ├── qemu-smoke.yml
    ├── release.yml
    └── termux-nightly.yml
```
Rule: **`internal/cli` may import everything; nothing imports `internal/cli`.** `colabapi`, `runtime`, `contents`, `sshx` never import `state` or `cli` (they take plain values), which keeps them promotable to a public module **after extracting the `logx`/`platform` leaf packages they import** (protocol packages import `logx` Secret/logger; `contents`/`sshx` also import `platform`; WS2 P2-3, 2026-12-09).

### CLI god-package extraction plan (B-12, 2026-12-09)

`internal/cli` is the de-facto second composition root (WS2 P1-4: ~26k lines, commands importing `app`+`state`+protocol packages directly). Extraction is incremental — no big-bang split. `register.go` already centralises registration through exported `RegisterXCommands(root)` helpers, so each family extraction only changes that call, its import, and the family's tests. What blocks every candidate today is the same set of unexported `cli` helpers: a subpackage under `internal/cli/<family>cmd` that `cli` imports cannot itself import `cli` (import cycle), so exporting helpers from `cli` does not help — they must move *down* to a leaf first.

Dependency findings (grep-verified 2026-12-09; line numbers at that date):

| Family | Unexported `cli` identifiers used | Reverse dependencies |
|---|---|---|
| `compat.go` (142 lines) — smallest blocker set | `depsOf` (`root.go:42`), `noArgs` (`helpers.go:112`), `noTTLEnforcementAnnotation` (`root.go:426`); no `exitf`/`usagef` | `compatFetch` seam referenced only by `compat_test.go` |
| `logout.go` (99) | `depsOf`, `noArgs`, `exitf` ×3 | tests reference unexported `logoutCommand`, `mapError`, `exitError` |
| `audit.go` (120) | `depsOf`, `noArgs`, `noTTLEnforcementAnnotation`, `exitf(code, "")`, `currentAccountName` (`account.go:69`) | `NewAuditCommand` reached only via `register.go` |
| `budget.go`+`cost.go`+`maxcu.go` (214+93+201) | `depsOf`, `noArgs`, `noTTLEnforcementAnnotation`, `usagef`, `exitf`, `explainRequested` (`explain.go:16`), `envOr` (`root.go:454`); intra-cluster `sampleCCU` | `guardBudget` called from `run.go`, `ssh.go`, `env.go`, `detach.go`, `session.go`; `sampleCCU` from `usage.go`; `precheckRunCU`/`runCUMonitorStarter`/unexported `runCUMonitor.breached` from `run.go`; `budgetCheckFn` seam overridden in `ssh_test.go`/`budget_profile_test.go` |

Ordered sequence:

1. **Shared leaf first** (`internal/cli/shared`, imports only `cobra`+`app`+stdlib): move the no-TTL annotation constant and its `suppressed` predicate, the `noArgs`/`exactArgs`/`maxArgs` validators, and the exit-error primitives (`exitError`, `exitf`, `usagef`, `exitCausef`) into the leaf; `cli/errors.go` keeps the `mapError` table and typed sentinels, delegating construction to the leaf, with thin aliases in `cli` so existing call sites compile unchanged. Effort **S**, risk **low** (mechanical move; the `cli` suite guards behaviour). **Done 2026-12-09 (batch I4, B-12 steps 1–3)** — `ExitError` fields are exported (`Code`/`Msg`/`Cause`) because `cli` aliases the type and cannot reach unexported fields of it; the few direct field reads (`root.go` execute tail, `execution.go` `redactedExecError`, and the `cli` test harnesses) were renamed accordingly.
2. **Deps context accessor in the leaf**: move the deps context key with `WithDeps`/`depsFromContext`/`depsOf` (renamed exported) into the leaf — one key, moved not duplicated; `root.go` delegates. (`internal/app` does not import `cobra`, so the accessor cannot live there without pulling `cobra` into `app`; the leaf may.) Effort **S**, risk **low–medium** (a duplicated context key would silently lose the injected graph). **Done 2026-12-09 (batch I4)** — the key now exists only in `internal/cli/shared/deps.go`; `cli.WithDeps`/`depsFromContext`/`depsOf` are thin delegating wrappers.
3. **Extract `compat` first** to `internal/cli/compatcmd` with exported `RegisterCompatCommands(root)`; `register.go` calls it. `compatFetch` moves with the family. Command-level tests stay in `package cli` (the harness lives there) driving the root; snapshot-unit tests move with the family. Effort **S–M**, risk **low**. **Done 2026-12-09 (batch I4)** — `internal/cli/compat.go` is now `internal/cli/compatcmd/compat.go`; the seam is exported as `CompatFetch` because the command-level tests stay in `package cli` and drive it through the root. All `compat_test.go` tests are command-level (none are snapshot-unit tests), so the file stayed in `package cli`.
4. **Extract `audit`** to `internal/cli/auditcmd`, after `currentAccountName` moves behind an `app`-level accessor (coordinate with the B-09 account-factory work in `account.go`). Effort **M**, risk **medium** (account-isolation semantics, H-07). **Done 2026-12-09 (batch J1)** — `internal/cli/audit.go` is now `internal/cli/auditcmd/audit.go` with exported `NewAuditCommand`/`RegisterAuditCommands`, using `shared.DepsOf`/`shared.NoArgs`/`shared.NoTTLEnforcementAnnotation`/`shared.Exitf` directly; `register.go` calls `auditcmd.RegisterAuditCommands(root)`. The blocker moved behind `app.Deps.CurrentAccountName()` (`internal/app/session_default.go`: injected `Account` > `GOLAB_ACCOUNT` via `ConfiguredAccountName("")` > registry `Active()` > `account.DefaultName`, replicating cli's former `accountRegistry`/`accountConfigDir` fallback including the platform config dir); cli's `currentAccountName` is a thin delegating wrapper so existing cli callers are unchanged. `auditExitCode` moved unexported with the family (no test referenced it). All `audit_test.go` tests are command-level (harness in package cli) and stayed in `package cli`; the `addIfMissing` helper in `new_commands_test.go` now passes `auditcmd.RegisterAuditCommands` (compat precedent).
5. **Extract `logout`** to `internal/cli/logoutcmd` (leaf `exitf` covers its exits; export the constructor the unexported `logoutCommand` becomes). Effort **S–M**, risk **low**. **Done 2026-12-09 (batch J1)** — `internal/cli/logout.go` is now `internal/cli/logoutcmd/logout.go`; unexported `logoutCommand` became exported `LogoutCommand`, with exported `RegisterLogoutCommands(root)` (auditcmd shape); `register.go` calls `logoutcmd.RegisterLogoutCommands(root)`. Post-I4 logout returns bare errors (no `exitf` remains), so only `shared.NoArgs`/`shared.DepsOf` and `d.CurrentAccountName()` were needed. All `logout_test.go` tests stayed in `package cli` (the harness uses `mapError`/`exitError`); `runLogout` now builds `logoutcmd.LogoutCommand()`.
6. **Budget cluster last**: first lift `guardBudget`/`sampleCCU`/the run-CU monitor behind exported service APIs (they are called from `run`, `ssh`, `env`, `detach`, `session`, `usage`, and `run.go` reads the monitor's unexported `breached` field), then move `budget`/`cost`/`maxcu`. Effort **L**, risk **high** — do not start until steps 1–5 have landed. **Preparatory assessment 2026-12-09 (batch J1) — not lifted: no clean, low-risk lift exists within one batch's owned files.** Evidence: (i) `app` cannot import `internal/cli/shared` (`shared/deps.go` imports `app`), so an app-level guard cannot return `shared.ExitError` — the exit-2 invalid/explicit-profile (`budget.go:133,138`) and exit-1 denied results would need a new app-typed error translated at every caller (`session.go:235`, `ssh.go:147,157`, `env.go:264`, `detach.go:100`, `run.go:407`); (ii) `guardBudget`/`budgetProfileName` read root persistent flags (`budget-profile` Changed/GetString, `budget.go:154,171`), `explainRequested` reads `GetBool("explain")` (`explain.go:16-22`) and the fallback is cli's `envOr` (`root.go:480`) — `app` imports no cobra today (step-2 rationale), so a lift needs plain-value parameters threaded through all call sites or a cobra dependency in `app`; (iii) the seams are cli package vars overridden by cli tests — `budgetCheckFn` (`budget.go:107`; `ssh_test.go:103`, `budget_profile_test.go:75`), `ccuLedgerPath`/`costNow` (`cost.go:19-20`; `cost_test.go:22,66`), `runCUMonitorStarter` (`maxcu.go:99`; `maxcu_test.go:172`) — moving the functions strands those overrides unless the seams become exported app/`Deps` fields and four test files change; (iv) `run.go:512` reads unexported `cuMon.breached.Load()`, `startRunCUMonitor` mutates `d.Stderr` to a `syncWriter` (`maxcu.go:148-149`) and `maxcu_test.go:91,113,135` call `runCUMonitorLoop` directly — needs an exported `Breached()` plus `run.go`/`maxcu_test.go` edits; (v) the call graph (`sampleCCU` at `cost.go:26` called from `budget.go:59,187`, `usage.go:21`, `maxcu.go:155,180`; `guardBudgetWithPolicy` at `budget.go:181`) lives entirely in files this batch must not move, so a wrapper-only lift in `app` would duplicate the ledger-append logic rather than move it. Recommended sequence for a dedicated step-6 batch owning `budget`/`cost`/`maxcu`/`run`/`usage` plus their tests: move `explainRequested`/`envOr`/profile-flag reading to `shared` as plain values, define the app service API returning typed denial errors, export `Breached()`, relocate the seams to `app`/`Deps`, then move the files.

Do not duplicate the annotation string or the deps context key inside a subpackage as a shortcut: both must stay single-sourced in the leaf, or annotation/context handling will drift silently.

## 3. Key interfaces (sketch)

```go
// colabapi
type Client interface {
    Assign(ctx context.Context, req AssignRequest) (Assignment, error) // handles XSRF, retry, reconcile
    Unassign(ctx context.Context, endpoint string) error
    List(ctx context.Context) ([]ListedAssignment, error)
    Usage(ctx context.Context) (Consumption, error)
    CredentialsPropagation(ctx context.Context, endpoint string) *CredProp // dryrun/propagate flow
}
type AssignRequest struct {
    NotebookHash uuid.UUID; Variant Variant; Accelerator Accelerator; HighMem bool
}

// runtime
type Runtime interface {
    Attach(ctx context.Context, s Target) (Kernel, error)          // creates/reuses kernel, returns effective IDs
}
type Kernel interface {
    Execute(ctx context.Context, code string, o ExecOptions) (Result, error)
    Restart(ctx context.Context) error
    Interrupt(ctx context.Context) error
    Shutdown(ctx context.Context) error
    Close() error                                                   // closes WS only
}
type ExecOptions struct {
    IdleTimeout time.Duration            // 0 = unlimited
    AllowStdin  bool
    OnOutput    func(Output)             // streaming hook
    StdinHook   func(prompt string) (string, error)
    ColabRequestHook func(Request) (handled bool)
}
type Result struct { Outputs []Output; Status string; ExecutionCount *int }

// auth
type TokenSource interface{ Token(ctx context.Context) (*oauth2.Token, error) } // from x/oauth2
type Provider interface{ HTTPClient(ctx context.Context, scopes []string) (*http.Client, error) }
type TokenStore interface{ Load() ([]byte, error); Save([]byte) error; Delete() error }

// state
type Store interface {
    List() (map[string]Session, error); Get(string) (*Session, error)
    Put(Session) error; Delete(string) error
}
```

All I/O-bearing functions take `context.Context`. **No package-level mutable state** except one `sync.Once` Termux net-fix (`platform`).

## 4. Concurrency model of the kernel client

```mermaid
flowchart LR
    WS[(WebSocket)] --> R[single reader goroutine]
    R --> D{dispatch by channel}
    D --> I[iopub chan]
    D --> S[shell chan]
    D --> T[stdin chan]
    D --> X[colab_request hook]
    E[Execute()] --> W[writer mutex] --> WS
    E -- select --> I & S & T & timer & ctx
```
* One reader, one writer (mutex). Channel buffers sized so a slow consumer applies back-pressure rather than dropping messages.
* `Execute` is a `select` over iopub, shell, stdin, `ctx.Done()` and an **idle timer reset on every received message** (identical semantics to upstream, §3.4 of doc 02).
* `ctx` cancellation (SIGINT) → `Interrupt()` (REST) then wait for idle; a **second** SIGINT force-closes. (Behaviour change, DEC-05.)
* The `colab_request` hook runs **on the reader goroutine before queueing**, exactly as upstream intercepts in `on_message`; it must not block (long human waits happen in a separate goroutine that later sends the stdin reply).
* WS ping every 60 s; read limit raised to ≥ 64 MiB (configurable).

## 5. Error model
* Typed errors: `colabapi.StatusError{Code, Body}`, `colabapi.ErrTooManyAssignments`, `runtime.ErrSessionLost`, `runtime.ErrKernelGone`, `runtime.ErrTimeout{Idle}`, `sshx.HandshakeError{Status, Body}`.
* `errors.As`/`errors.Is` everywhere; **never** string-match "404"/"401".
* The CLI layer maps errors to `[colab] …` messages and exit codes in the central table in `internal/cli/errors.go`, so messages stay identical to upstream and are unit-testable. The table is the destination rather than the whole story: deliberate per-command overrides (usage exit-2 validation, direct `exitf(1, …)` reports with command-specific prefixes, variable script exit codes) are catalogued with dated grep counts in the `mapError` comment in `errors.go` and are migrating incrementally — e.g. `pruneLost` session-lost handling now routes through the table via the typed `sessionLostError` (B-10, 2026-12-09).

## 6. Paths, config and compatibility (ADR-004)

| Item | Linux | macOS | Windows | Termux |
|---|---|---|---|---|
| Config dir | `~/.config/colab-cli` (**same as Python**; `XDG_CONFIG_HOME` is deliberately not honoured so the session store stays shared with the Python CLI) | `~/.config/colab-cli` (**same as Python**, not `~/Library/…`) | `%APPDATA%\colab-cli` (Python used `~\.config\colab-cli`; migrate if found) | `$HOME/.config/colab-cli` |
| OAuth client file | `~/.colab-cli-oauth-config.json` | same | `%USERPROFILE%\.colab-cli-oauth-config.json` | same |
Override: `--config` (sessions file) and `COLAB_CONFIG_DIR`.
Compatibility promises: read/write `sessions.json` and `settings.json` with the **same schema** (extra fields allowed; Python ignores unknown keys); read `history/*.jsonl`; read the existing keyring entry (`google-colab-cli`/`oauth_token`) as a one-time import.

## 7. Output and exit-code contract (ADR-012)
* Program output → stdout; **all `[colab] …` diagnostics → stderr** (deviation, DEC-07; `run`/`ssh` already do this).
* Colour/markdown/images only when stdout is a TTY and `NO_COLOR` is unset; Kitty-graphics only on TTY.
* Exit codes exactly as doc 01 §7. Cobra usage errors map to **2**.
* `--help` lists commands alphabetically.

## 8. Logging (ADR-011)
`log/slog`, **off by default**. `--logtostderr` or `COLAB_DEBUG=1` enable; file logging goes to `colab.log` with size-capped rotation (default 5 × 2 MiB). Redaction is **typed** (a `Secret` string type whose `LogValue()` returns `"REDACTED"`) plus a defensive regex pass for free-form bodies. Tokens, codes, secrets, `Authorization`, `Cookie`, `X-Colab-Runtime-Proxy-Token`, `X-Goog-Colab-Token` never reach any sink. A test asserts this against golden transcripts.

---

## 9. Architecture Decision Records

### ADR-001 · Naming, module and Go version
**Decision.** Repo/module `github.com/<owner>/colab-go`; binary **`colab`** (drop-in) with an install-time alias option `colab-go`. Latest stable Go at kickoff, pinned with a `toolchain` directive; CI also builds with the previous minor.
**Why.** Agents/scripts call `colab` and shebangs resolve via `$PATH`. The names `colab-cli` are already taken on PyPI and crates.io, so avoid them as the *distribution* name.
**Caveat.** If Python `colab` is also installed, PATH order decides who wins (upstream's `AGENTS.md` #8 describes exactly this trap); `golab version` prints the implementation (`golab <version> (compatible with google-colab-cli 0.8.x+HEAD)`, with `<version>` from `internal/version.Number`). The original `colab-go …` text above is historical.
**Branding.** Unofficial. Must not imply Google endorsement ("Colab" is Google's mark).

### ADR-002 · Static builds, `CGO_ENABLED=0`, everywhere including Termux
**Decision.** Ship pure-Go static binaries; on Termux ship **`linux/arm64` (and amd64/arm)**, not `GOOS=android`, plus an in-binary Android shim (ADR in doc 04 §Termux).
**Why.** Verified in the research sandbox (Go 1.22.2): `GOOS=android CGO_ENABLED=0` *does* compile but yields a PIE whose interpreter is `/system/bin/linker64`; independent projects report that such binaries cannot resolve DNS and can mis-read `argv` when started through the linker. Static `linux/arm64` binaries run under Termux but need the DNS/CA shim.
**Alternatives rejected.** Cgo/NDK builds (CI complexity, no cross-compile); relying on `termux-chroot`/proot (extra user setup).
**Revisit if** the Termux community Go toolchain patches (resolv.conf, CA path) prove stable → add a `termux-packages` recipe.

### ADR-003 · CLI framework: `spf13/cobra`
**Why.** Per-command `SetInterspersed(false)` + `--` handling match `colab run script.py --script-flag` and `colab ssh -- CMD` (upstream needed `context_settings` hacks in Typer, `AGENTS.md` #20). Shell completion for bash/zsh/fish/**PowerShell** out of the box; wide ecosystem.
**Alternatives.** `kong` (cleaner structs, weaker completion), `urfave/cli/v3`.
**Rule.** Interspersed parsing disabled on `run` and `ssh`; unknown flags after the script path are forwarded verbatim; `--env` accepted both before and after the script (upstream parses both).

### ADR-004 · State: same files, locked, atomic
**Decision.** Same JSON schema and locations; every write = write temp in the same dir → `fsync` → atomic rename (Windows: `MoveFileEx` replace); `.bak` of the last good file; **parse failure aborts** with a clear message instead of treating the file as empty (fixes D-1). Cross-process locking via `.lock` file (`flock`/`LockFileEx`). Session names validated (fixes D-2).
**Why.** Compatibility with Python state + removing silent data loss.

### ADR-005 · SSH: embedded client by default, bridge for external tools
**Decision.**
* `colab ssh` / `colab ssh -- CMD` use `golang.org/x/crypto/ssh` over a `net.Conn` made from the WebSocket (`websocket.NetConn`). **No system `ssh`/`ssh-keygen` needed**; the public-key header is derived natively from the private key (or `.pub`).
* `colab ssh --proxy-mode` keeps the stdio bridge so OpenSSH, VS Code Remote-SSH, JetBrains Gateway, `scp`, `rsync` work.
* Auth order: `--identity` → ssh-agent (`SSH_AUTH_SOCK`; Windows OpenSSH agent named pipe; Pageant) → `~/.ssh/id_ed25519` → `id_ecdsa`. RSA never auto-selected (server rejects it).
* **Host keys:** accept any (like upstream's `StrictHostKeyChecking=no`). Justification: VM host keys are regenerated per runtime and the channel is already TLS-authenticated to Google with a bearer token. We document it, pin nothing, and do not ship a `known_hosts` file. (A gosec suppression with an explanatory comment is required.)
* PTY/raw-mode/resize handled with `x/term` plus Windows console-mode code; resize via `SIGWINCH` on Unix and a 250 ms poll on Windows.
**Why.** Removes the largest platform liability (Windows/Termux often lack a usable OpenSSH client) and the ProxyCommand-quoting class of bugs (doc 01 §8.11).
**Risk.** Behavioural divergence from OpenSSH (agent forwarding, `~/.ssh/config`, ControlMaster) → keep `--proxy-mode` documented as the escape hatch.

### ADR-006 · Token storage tiers
**Decision.** (1) OS keyring (`zalando/go-keyring`: Keychain / Credential Manager / Secret Service) with a **hard 5 s probe timeout** cached per process; (2) fallback **0600 file** in the config dir (ACL-restricted on Windows) with a one-line stderr notice; (3) optional passphrase-encrypted file (`COLAB_TOKEN_PASSPHRASE`, age/scrypt). Store the **refresh token + metadata only** and mint access tokens on demand (keeps blobs under Windows Credential Manager's ~2.5 KB limit and shrinks exposure).
**Termux/headless Linux** default to tier 2 (no Secret Service).
**Import.** On first run, read Python's keyring entry and the legacy `token.json` and convert.
**Why.** Python's behaviour on locked keyrings was a 30 s stall; fail fast and fall back.

### ADR-007 · WebSocket library: `coder/websocket`
**Why.** Context-aware, `NetConn()` adapter (needed by `x/crypto/ssh`), custom headers and subprotocols, configurable read limit, active maintenance. **Alternative:** `gorilla/websocket` (revived, but needs a hand-written `net.Conn` adapter).
**Rule.** Always `SetReadLimit` explicitly; never rely on the default.

### ADR-008 · Own Jupyter client (no dependency)
**Decision.** Implement ~600 LOC: REST kernel lifecycle, default-protocol framing (JSON + binary-buffer variant), channel dispatch, output accumulator (doc 02 §3.5), stdin, `colab_request`. No third-party Jupyter library exists in Go that is maintained and Colab-compatible.
**Hardening.** Fuzz the frame decoder; cap message sizes; validate offsets exactly as upstream does.

### ADR-009 · Execution engine behaviours
1. Idle-timeout semantics identical to upstream (reset per message; ≤0 unlimited).
2. Optional `kernel_info_request` handshake before the first execute (behind a flag, default **off** for parity until spike S1 shows it helps).
3. SIGINT → interrupt then graceful stop (DEC-05).
4. Always persist the **effective** kernel id (fixes the stale-id bug in doc 02 §3.2).
5. Streaming and stdin become **compatible** (upstream forbids the combination): needed for interactive `auth`/`drivemount`.

### ADR-010 · Rendering and REPL
Rendering: `glamour` for markdown, `html-to-markdown` for `text/html`, raw passthrough for ANSI, Kitty protocol for PNG/JPEG on TTY (also saved to `--output-image` or a temp file, exactly as upstream). REPL sits behind `repl.Frontend`; choose between `reeflective/readline`, Bubble Tea `textarea`, or `go-prompt` fork in spike **S7** by testing **Windows Terminal, conhost, Termux, tmux** (multi-line paste, Enter vs Alt-Enter, `Ctrl-J`). `chroma` supplies Python highlighting. REPL is P1: the rest of the tool must not depend on it.

### ADR-011 · Logging: see §8.

### ADR-012 · Output/exit contract & deprecations: see §7.

### ADR-013 · Test hooks
Upstream cannot point the CLI at a fake backend. golab's tests inject a fake composition root (`internal/testutil/fakecolab`, `fakekernel`, `fakesshd`) through the `Deps` context instead of pointing the real CLI at another host — **no `-tags testhooks` build tag exists**; that mechanism was considered and not implemented, and nothing may redirect bearer tokens to an arbitrary host in a release binary. For differential tests against the Python CLI an HTTPS-intercepting proxy is the documented approach (doc 07 §Differential).

### ADR-014 · Release engineering
GoReleaser; `CGO_ENABLED=0 -trimpath -buildvcs`; reproducible builds; SHA-256 checksums; **cosign keyless signatures + SBOM (syft)**; an updater that verifies checksum **and** signature against a pinned identity; channels in doc 04 §Distribution.

**Implementation note (2026-11-23).** `internal/update` uses
`sigstore-go/pkg/verify` with the public-good TUF trust root: Fulcio CA-chain
validation, Rekor inclusion proof and SET, certificate-time checks, an OIDC
issuer/SAN pinned to this repository's release workflow, and an in-toto digest
bound to the downloaded bytes. A second signed CycloneDX/SPDX attestation is
**required** — GoReleaser must publish `*.sbom.sigstore.json` or `Check` fails
with `ErrMissingSBOM`. Fulcio CT SCT checking **is enforced** in production
(`internal/update/verify.go:157-163` adds
`verify.WithSignedCertificateTimestamps(1)`; only an explicit test-CA opt-out
for SCT-less bundles can relax it, and a present SCT is still verified). TUF
refresh and live release verification still need a human. Signed bundles must be
sigstore v0.3 protobuf format — legacy cosign bundles pass `cosign verify-*` but
break `golab update --install` (see `docs/CONFORMANCE.md` §4).

## 10. Dependency shortlist (verify licence/maintenance at kickoff)

`spf13/cobra` · `coder/websocket` · `golang.org/x/{oauth2,crypto,term,sys}` · `zalando/go-keyring` · `gofrs/flock` or `rogpeppe/go-internal/lockedfile` · `google/uuid` · `charmbracelet/glamour` · `JohannesKaufmann/html-to-markdown` · `alecthomas/chroma` · `creativeprojects/go-selfupdate` (or in-house) · `pkg/browser` (+ Termux `termux-open-url`) · `kballard/go-shellquote` (or in-house POSIX quoting) · test: `stretchr/testify` or stdlib only.
Policy: **minimise**; each dependency needs a one-line justification in the root `DEPENDENCIES.md`; `govulncheck` and `go mod verify` in CI.
