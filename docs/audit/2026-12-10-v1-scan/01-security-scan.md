# Security scan — 2026-12-10 v1.0.0 delta audit (scan 1 of 2)

> Owner: Security Lead (`security/security-lead`). Scope: whole repo at HEAD
> `6c6c9a6` (CI all green per `00-record.md`), read-only delta audit against
> `docs/audit/2026-12-09/04-security-audit.md` (F-01..F-12). No code changed,
> no builds or tests executed (CI is the build evidence); method was
> grep-driven hunting plus reading context for every candidate, `git log` /
> `git diff 3d9b024..HEAD` for scope, and reading (not executing) the two
> gate scripts. No live probes, no token values read or printed.
> British English throughout.

## 0. Verdict

**GO for v1.0.0. No Critical, High or Medium findings in the delta.**
Both Medium findings from the 2026-12-09 audit (F-01 argv token, F-02
fail-open budget guard) are verified closed at HEAD, and every other
prior finding is closed except the previously accepted Info/Low residuals
(F-08, F-10), which are unchanged. The delta work (mount-drive wiring,
streaming contents decode, agent-signers cache, Windows DACL, update
flock and initial-URL allowlist, profile-authoritative auth resolution,
B-10/B-12 error-path refactors, installer hardening) introduces no new
exploitable hole; what remains is one Low worth a cheap pre-tag fix
(N-01, swallowed `MakePrivate` errors) and Info-level residuals that can
be accepted and tracked.

## 1. Evidence runs (commands actually executed, all read-only)

| Command | Result |
|---|---|
| `git rev-parse --short HEAD`; `git log --oneline 3d9b024..HEAD`; `git diff --stat 3d9b024..HEAD` | HEAD `6c6c9a6`; 214 files changed since the audited HEAD, dominated by Waves A–D remediations plus the delta items in §3 |
| `git diff 3d9b024..HEAD -- go.mod go.sum DEPENDENCIES.md` | **Empty** — no dependency changes since the last audit; `internal/namecheck` and `internal/cli/shared` are internal packages |
| Python comparison (read-only) of first `require` block vs `DEPENDENCIES.md` rows | 29 direct requires; missing: none; extra rows: none |
| Greps: `InsecureSkipVerify`, `DefaultTransport`, `signal.Reset`, `CreateTemp`, `http://`, `test.v`, `Reveal()`, `MakePrivate(` | Zero production `InsecureSkipVerify`; sinks detailed per finding below |
| Module-source reads in `golang.org/x/sys@v0.50.0` (`windows/security_windows.go`) | `GetNamedSecurityInfo` (:1479), `ACLFromEntries` (:1523), `TrusteeValueFromSID` (:1145), `(*SECURITY_DESCRIPTOR).Owner` (:1277), `PROTECTED_DACL_SECURITY_INFORMATION` (:962) — the citations in `platform_windows.go:19-27` are accurate |
| `git show ff2b80c` redaction lines | B-10 J2 removed inline `logx.Redact(err.Error())` at ~76 sites; the generic `mapError` case applies the identical `logx.Redact` to the whole message (§4, N-03 context) |
| Read `scripts/check-redaction.sh`, `scripts/check-paths.sh` | Logic sound as a floor (§6); not executed per instructions |

Not run: `make check`, govulncheck (verified as pinned CI configuration,
§5), any live flow. CI green is taken from the orchestrator record, not
re-proven here. Anything not verified against module source is labelled
*inferred*.

## 2. Prior-audit remediation status (F-01..F-12 at HEAD)

| ID | Prior severity | Status at `6c6c9a6` | Evidence |
|---|---|---|---|
| F-01 MCP token on argv | Medium | **Closed** | `--auth-token`/`-auth-token` flags removed at both entry points (`internal/cli/mcp.go:62-64`, `internal/mcpserver/serve_flags.go:199`); token is env-only (`serve_flags.go:111-116` `GOLAB_MCP_AUTH_TOKEN`, trimmed, never logged by construction) |
| F-02 Budget guard fails open on missing profile | Medium | **Closed** | Explicitly requested profile (flag `Changed`, or `GOLAB_BUDGET_FILE`/`GOLAB_BUDGET_PROFILE` set) now fails closed exit 2 on missing file/profile (`internal/cli/budget.go:122-140`); silent no-op retained only for the never-configured default |
| F-03 SSH key resolved after allocation | Low | **Closed** | `resolveSSHIdentityBeforeAllocation` (`internal/cli/ssh.go:213-233`, called at `:306`) resolves and signer-checks before `resolveSSHTarget`; material passed via `RunWithKey` (`internal/sshx/runner.go:49-51`); matching is by public-key equality (`keys.go:40-55`), not mere presence |
| F-04 MCP cross-origin / plaintext token | Low | **Closed for cross-origin; residual Info** (N-09) | `http.NewCrossOriginProtection()` is outermost on `/mcp`, wrapping bearer auth (`internal/mcpserver/mcpserver.go:291-304`); safe methods still hit bearer auth inside. Residual: token-authenticated non-loopback binds still serve plaintext HTTP with no startup warning (`mcpserver.go:401-406`) |
| F-05 `bundle verify --env` bypassed budget guard | Low | **Closed** | `guardBudget` called before `createSession` (`internal/cli/env.go:264`), sixth and final allocation caller |
| F-06 Windows `MakePrivate` no-op | Low | **Closed, residual Low** (N-01) | Owner-only protected DACL via x/sys (`internal/platform/platform_windows.go:31-73`), error-returning contract (`:29-30`), CI-asserted single-ACE test (`platform_windows_test.go:18-79`). Residual: five call sites swallow the error |
| F-07 Installer/update hardening (initial URL, tar links, ps1 downgrade, `CleanupOld`) | Low | **Closed, residuals Info** (N-04, N-05) | Initial-URL allowlist in `getBytes` (`internal/update/http.go:182-192`); `install.sh` `reject_unsafe_archive_members` before both extractions; ps1 member/total caps (`install.ps1:257-288`) and manual-redirect loop (§3); `CleanupOld` refuses to delete `.old` when target missing (`internal/update/install.go:388-391`) |
| F-08 Plain-string credential copies | Info | **Still open (accepted)** | `internal/runtime/rest.go:26,58` still stores the proxy token as a plain `string`; no logging path found, unchanged from the prior audit |
| F-09 VM-side secret persistence | Low | **Closed** | Combined prelude+cell gets `StoreHistoryDisabled` whenever injected values are present in exec (`internal/cli/execution.go:509-511`), run notebook (`run.go:584-586`) and run script (`run.go:655-657`); detached runner unlinks `payload.b64` after reading it (`internal/detach/detach.go:192-196`), watchdog never reads it. Residual by design: injected values live in the VM process environment for the run's lifetime, on the user's own VM |
| F-10 Library-level host override in `colabapi.New` | Info | **Still open (accepted)** | `parseBase` still accepts any `http(s)` base (`internal/colabapi/client.go:144-156`); the shipped CLI never exposes it (root config sets no domain/public-API values; app defaults pinned). Internal-API footgun only, as before |
| F-11 Tokeninfo one-shot GETs on `DefaultTransport` | Info | **Closed, residual Info** (N-10) | Both sites now use `auth.TunedTransport()` with explicit connect/TLS/header/idle timeouts (`internal/cli/utility_extra.go:156`, `internal/cli/account.go:104`; transport at `internal/auth/auth.go:357-372`). Residual: `trace.Wrap` nil-next fallback |
| F-12 History export does not re-redact | Low | **Closed for export; cross-process resume sub-residual Info unchanged** | `ExportWithSession` re-runs `redactJSONValue` + free-form redaction on every payload and the session name (`internal/history/export.go:31-72`). `resume` still cannot apply the original process's value-specific `execRedactor` (different process; history-layer redaction only) — accepted residual from the prior audit |

No prior Critical/High item existed, and none was found regressed.

## 3. Delta findings (new, severity order)

### N-01 — Low — `MakePrivate` errors swallowed at five write sites, including the primary state write

- **Where:** `internal/state/state.go:579` (`writeJSON` ignores the error
  after `ReplaceAtomic`); `state.go:527,533` (`.bak` refresh, both the
  hard-link and copy paths — the `.bak` carries the same session tokens);
  `internal/sshx/hostkey.go:304` (after `ReplaceAtomic`); `internal/history/logger.go:53`
  (legacy-file sweep). Contrast the contract at
  `internal/platform/platform_windows.go:29-30` ("Any failure returns an
  error: callers must never believe the file is private when it is not")
  and the sites that do propagate (`state.go:416,439`, `account.go:257`,
  `auth/tokenstore.go:301`).
- **Attack scenario:** Windows host whose profile-dir ACL is looser than
  expected (the original F-06 scenario: shared/redirected profile) **and**
  where `SetNamedSecurityInfo` fails (e.g. a filesystem that rejects ACL
  changes). `sessions.json`/`settings.json` are written with the temp
  file's inherited ACL and the failure is silent. Mitigations already in
  place keep this Low: on Unix the temp file is `Chmod 0600` before the
  rename (`state.go:557`), and the read paths re-attempt `MakePrivate`
  and fail closed (`state.go:415-418`, `hostkey.go:238-242`), so the
  loose file typically surfaces as a loud load error rather than quiet
  exposure. The account registry load skips the Windows self-heal
  (`account.go:189`) but its write path propagates (`account.go:257`).
- **Remediation:** propagate the error from `writeJSON` and
  `FileHostKeyStore.write` (both already return errors); for the `.bak`
  refresh and history sweep, return or at minimum log a redacted warning
  instead of `_ =`. Small, recommended before the tag.

### N-02 — Low — Streaming contents scanner retains unbounded bytes on hostile-server paths; spool falls back to memory silently

- **Where:** `internal/contents/contents.go` — `readString` reads whole
  scalar fields with `io.ReadAll` (`:1112-1122`, used for
  name/path/type/format/mimetype/times); `readLiteral` accumulates an
  unbounded token (`:1126-1147`); `captureRawValue` retains non-string
  content whole (`:1372-1449`, documented residual for notebook/directory
  content); the retained (`dst == nil`) path reads the whole decoded
  payload (`:905-910`, by design); and on the streaming path a failed
  spool `os.CreateTemp` silently falls back to an in-memory
  `bytes.Buffer` (`:1009-1011`). The skip path is correctly bounded by
  depth (`skipValue` depth cap 1000, `:1271-1273`).
- **Attack scenario:** a compromised or malicious contents endpoint (the
  token-bearing runtime-proxy URL from the control plane) returns a
  multi-gigabyte scalar field, literal, or content-before-format payload
  (spool-to-disk has no total cap either). The CLI exhausts memory (or
  temp disk) and dies — denial of service of the user's own CLI by a
  server their session already trusts with their files. No code execution
  or cross-boundary leak was found: decoded bytes go only to the
  caller-chosen destination (temp file in the destination directory,
  `Chmod 0600`, `Sync`, atomic rename — `recursive.go:420,514-525`), and
  every directory entry passes `validateEntryName` plus canonical
  containment (`recursive.go:449-455,546-564`); the server-supplied
  `path` field is ignored for placement.
- **Remediation:** cap scalar-field/literal sizes (e.g. 1 MiB) and the
  spool/response total; on the `dst` path fail closed instead of the
  silent memory fallback when temp creation fails.

### N-03 — Low — Direct `exitf`/`usagef` interpolations and `flagError` bypass the generic redactor (pre-existing class, unchanged by B-10)

- **Where:** `mapError` returns any `*exitError` passthrough unredacted
  (`internal/cli/errors.go:136-139`). Direct sites interpolating errors
  therefore reach stderr verbatim: ~19 sampled sites (`account.go:230,243,248,350,411,509`,
  `budget.go:41`, `run.go:308,404`, `vm_commands.go:366-376`,
  `detach.go:85`, `sync.go:104`, `ssh.go:288`, `use.go:36`, `doctor.go:66`,
  `trace.go:39`, `init_gcp.go:64`, `root.go:502`) plus `flagError`
  (`errors.go:197`), which echoes cobra/pflag error text including
  user-supplied flag values.
- **Context (why this is not a B-10 regression):** the B-12 leaf move is
  semantics-identical (diff-verified: `shared.Exitf` is the same
  `fmt.Sprintf` construction), and the J2 conversions (`ff2b80c`) replaced
  inline `logx.Redact(err.Error())` with bare errors that the generic
  `mapError` case redacts with the identical function — redaction-neutral
  at those sites, and an improvement at the two previously *unredacted*
  direct reports (state-migrate newline-strip-only, and the ssh generic
  branch). The mapper exit-1 branches (`mapAgentOutError:58`,
  `mapBundleError:162`, `mapAssignFailure:168-185`, `mapSSHRunError:254,267`)
  are bare via the generic case; their exit-2 branches redact explicitly
  (`ssh.go:258,265`); `redactedExecError` applies the stronger
  value-specific exec redactor last (`execution.go:309-316`). The
  residual is the untouched direct-exit class: every site inspected wraps
  local validation/file errors that are secret-free by construction, with
  one self-inflicted exception — `flagError` (and `fetch` invalid-URL at
  `vm_commands.go:376`) can echo a user-pasted flag value/URL into their
  own terminal or CI log if they mistakenly paste a token there.
- **Remediation:** apply `logx.Redact` inside `flagError`; opportunistically
  redact the `err` operand at the direct sites above. Do not redact
  centrally in the `mapError` As-case without care: `redactedExecError`
  relies on receiving `ee.Msg` and applies its own stronger redactor.

### N-04 — Info — install.ps1 HttpClient fallback and curl path: transport hygiene behind the signature gate

- **Where:** `install.ps1:77-136` (`Save-Url`).
- **Checked sound:** initial URI must be `Ordinal` `https://` (`:79`);
  curl path pins every redirect with `--proto-redir '=https'` (`:84`);
  fallback uses `HttpClientHandler{AllowAutoRedirect=false}` with a
  manual loop (max 5 redirects, checked before following the next hop,
  `:101-128`) requiring each `Location` to be absolute HTTPS (`:103`);
  response, streams, client and handler are disposed in `finally` blocks
  (`:110-133`); faults are unwrapped via `GetAwaiter().GetResult()`
  (PS 5.1 and PS 7 safe); `Expand-TarGz` size caps precede the
  `byte[]` allocation (`:286-288` before `:318`). If
  `System.Net.Http` cannot load on an old .NET Framework, the type
  reference throws and the install aborts — fail-closed, no silent
  downgrade to a weaker downloader. TLS 1.2 floor is set for .NET
  Framework (`:37`).
- **Residuals (Info):** (i) no host allowlist on fallback redirects — any
  HTTPS host is acceptable, unlike the Go updater's exact-host list
  (`internal/update/http.go:42-50`); (ii) no download-size cap on either
  path (`CopyTo`/`curl -o` unbounded until the 300 s per-request timeout),
  so a hostile CDN can fill the temp disk before the checksum gate runs;
  (iii) 300 s timeout is per-request, so a redirect chain can stretch the
  attempt to ~30 minutes. Integrity is unaffected throughout: SHA-256
  plus pinned-identity cosign verification precede any execution
  (`install.ps1:212-238`), and URLs are script-constructed constants, so
  no credential-bearing request is ever aimed by metadata.
- **Remediation:** allowlist the GitHub hosts in the manual loop and add
  a byte cap (e.g. `curl --max-filesize` and a counting stream copy).

### N-05 — Info — Update flock side effects: permanent `<exe>.lock` beside the binary, created at every startup

- **Where:** `internal/update/install.go:53-79` (lock path, bounded
  `TryLockContext`, timeout is a clean error — never proceed-unlocked);
  `internal/app/app.go:126-128` calls `CleanupOld` unconditionally at
  composition-root construction, on every invocation including
  `version`/`--help`.
- **Assessment:** the design is correct and documented — the lock file is
  deliberately not unlinked after `Unlock` because unlinking races a
  second opener into locking a different inode (`install.go:55-58`), and
  `CleanupOld` now also refuses to delete `.old` when the target is
  missing (`:388-391`, closing the prior folded F-07 item). Residuals are
  operational, not exploitable: (i) an empty 0600 `<exe>.lock` is left
  beside the binary forever (and created on first run even for read-only
  commands) — trivial install disclosure, possible friction with strict
  packaging-verification tooling in system directories; (ii) where the
  exe directory is not user-writable the startup attempt fails soft
  (`_ =` at `app.go:127`) but a later self-update fails at the lock —
  acceptable, since the rename would fail there anyway; (iii) startup can
  block up to the 10 s `cleanupOldLockTimeout` while a swap is in flight,
  then proceeds without deleting; (iv) the predictable `.lock`/`.old`
  names in a shared writable directory are pre-plantable, but write
  access to the exe directory already defeats self-update integrity
  (the temp file is created `0600` then `Chmod`ed to the target's mode,
  `install.go:305-319`; verification completes before any mutation,
  `:108-127`). No change recommended beyond documenting the side effect
  for distro packagers.

### N-06 — Info — Profile-authoritative auth resolution: env silently shadowed, unrecognised stored scope sets upgrade to full

- **Where:** precedence in `internal/app/app.go:328-346` (override >
  explicitly-changed flag > stored profile > env/default) with the
  explicitness plumbing at `internal/cli/root.go:122-124` (`flagChanged`
  checks merged, inherited and root-persistent flag sets, `:440-456`);
  env seeding at `root.go:83-84`; scope mapping at
  `internal/auth/scopes.go:115-123`.
- **Assessment — no cross-principal downgrade exists.** Every input
  (flag, env, stored profile) is controlled by the same user; an explicit
  `--scopes minimal` is privilege-reducing, and an explicit `--auth`
  switch goes through the scope-mode safety rule downstream (a narrower
  scope set forces fresh consent rather than reusing a broader token —
  invariant carried over from the prior audit §3.10, now fed by
  `EffectiveScopeMode` at `app.go:459`). Two surprises are worth an Info
  note: (i) `COLAB_AUTH`/`COLAB_SCOPES` set in the environment lose
  silently to a stored profile even when the operator intended the env
  value to govern this invocation (e.g. `COLAB_SCOPES=minimal` expecting
  least privilege while the profile's full set is used) — by design
  (P2-1), but `docs/USAGE.md:513` still presents `COLAB_SCOPES` as simply
  "Default for --scopes"; (ii) `ScopeModeFromScopes` maps *anything* that
  is not exactly the minimal set — including a hand-edited custom reduced
  set — to `full` (`scopes.go:119-122`), a scope upgrade versus the
  recorded intent. Only golab-written sets (full/minimal) can be recorded
  by the CLI itself, so (ii) needs a hand-edited registry.
- **Remediation:** document the precedence (flag > profile > env) at the
  env-var table in USAGE, and consider a one-line stderr note when an env
  value disagrees with the effective profile value.

### N-07 — Info — SSH lifecycle residuals: sticky agent cache, unbounded Pageant leg, uninterruptible keepalive request

- **Where:** `internal/sshx/keys.go:428-481` (cache),
  `internal/sshx/agent_unix.go:30-55`, `internal/sshx/agent_windows.go:24-67`,
  `internal/sshx/session.go:210-231` (keepalive loop).
- **Checked sound:** one cached connection for the process lifetime (the
  previous per-call dial leak is gone); `CloseAgentSigners` clears and
  closes the cached connection outside the mutex (`keys.go:440-450`);
  the Unix initial `Signers()` round trip is bounded by a read deadline
  that is cleared after a successful list so later signing does not
  inherit it (`agent_unix.go:41-54`); the Windows named-pipe leg races
  `Signers()` against `agentSignersTimeout` and closes the pipe on
  timeout, which also terminates the blocked pipeline read (`agent_windows.go:46-67`);
  spurious env suppression (`COLAB_TEST_AGENT`) is inert in release
  builds via the `test.v` gate (`keys.go:457-462`); keepalive is
  default-off (`config.go:67-74`), has no CLI flag and is never enabled
  by the shipped CLI, and closes the client after two consecutive
  failures (`session.go:220-226`).
- **Residuals (Info):** (i) `loaded` caches a failed/empty dial for the
  process lifetime — correct for single-shot CLI invocations, stale for
  long-lived embedders until `CloseAgentSigners` is called; (ii) the
  Windows Pageant leg (`agent_windows.go:33-36`) has no timeout race,
  unlike the pipe leg — a wedged Pageant could block key resolution
  (*inferred* from the synchronous call shape; not verified against
  go-pageant internals); (iii) `keepAliveLoop` blocks inside
  `SendRequest` with no per-request deadline, so `done` cannot interrupt
  an in-flight probe — the goroutine exits when the transport eventually
  errors or the client is closed elsewhere. Library-only surface.

### N-08 — Info — mountDrive consent join waits for one reply; `waitForEnter` closes caller stdin on cancellation

- **Where:** `internal/cli/automation.go:559-647` (hook + goroutine +
  `joinBeforeClose`), `:100-106` (deferred ordering in `runAutomation`),
  `:254-298` (`waitForEnter`); wiring at `session.go:250-254`,
  `run.go:454-458`, `detach.go:129-135`.
- **Checked sound:** the join is registered *after* the kernel-`Close`
  defer, so LIFO order runs it first — the consent goroutine's deferred
  `colab_reply` is sent before `driveDone` signals, and `Close` follows
  (`automation.go:570-578,630-645`); the goroutine derives from the
  caller's context with a 600 s bound plus the 5-minute consent poll
  (`:601-604`, `:306-307`), and the root signal watcher cancels that
  context on first signal (`root.go:295-340`), so the join cannot hang
  unboundedly in the shipped paths; creation-time callers treat failure
  as warn-only with `logx.Redact` (`session.go:252`, `run.go:456`,
  `detach.go:132`); the mount path is `pyRepr`-quoted (`automation.go:550`)
  and the new flags are booleans only — no argv secret surface.
- **Residuals (Info):** (i) duplicate `dfs_ephemeral` hooks spawn
  additional goroutines but the join consumes a single `driveDone`
  signal, so a second goroutine's reply can still race `Close` and be
  lost (availability only; the buffered channel prevents a blocked
  sender leak); (ii) `waitForEnter`'s cancellation path closes the
  injected stdin (`automation.go:276-278`) — reachable only on the
  standalone `drivemount` Enter-prompt path (creation-time paths use
  polling), where the process is ending anyway. A second termination
  signal force-exits via the root watcher, bypassing the join by design.

### N-09 — Info — MCP plaintext warning still absent for token-authenticated LAN binds (F-04 residual)

- **Where:** `internal/mcpserver/mcpserver.go:398-414`. Non-loopback
  binds without a token are refused, and wildcard binds require
  `--allow-interfaces` plus token — that part holds. But with a token on
  a LAN address the server speaks plaintext HTTP with no startup warning
  (the existing warning fires only for the tokenless loopback case,
  `:404-406`), so the bearer token can be sniffed by a network-position
  attacker, as noted in the prior F-04(ii). One-line fix: warn whenever
  `!isLoopbackAddr(addr)`.

### N-10 — Info — `trace.Wrap` falls back to `http.DefaultTransport` when handed a nil transport (F-11 residual)

- **Where:** `internal/trace/trace.go:170`. Reachable only when the
  recorder is enabled (`GOLAB_TRACE`/explicit trace config) and a caller
  passes `nil` as the next RoundTripper; the shipped wiring passes the
  authenticated transport (`internal/app/app.go:474-478`), and the
  colabapi client clones/tunes caller transports
  (`internal/colabapi/client.go:186-228`). Library-level fallback only.

### N-11 — Info — Duplicate JSON keys in contents models decode inconsistently (first-wins content, last-wins format)

- **Where:** `internal/contents/contents.go:955-985` (string content
  discarded after the first; raw content kept-first `:981-984`), but
  `null` content does not mark the field handled (`:967-975`, so
  `{"content":null,"content":"x"}` keeps the second), and `"format"`
  duplicate keys overwrite (`:847-851`), so spool replay decodes with
  the *final* format (`:897-899`) while the format-first streaming path
  decoded with the format seen at content time (`:961-962`).
- **Assessment:** the Jupyter Contents API never emits duplicate keys;
  a hostile endpoint already controls the downloaded bytes, so the worst
  case is decode mismatch/corruption of the user's own download — no
  trust boundary is crossed. Recorded for completeness; treat all
  duplicate keys uniformly (first-wins) if the scanner is touched for
  N-02.

### N-12 — Info — `--env-file`/`--env` accept reserved credential names that `--secret` refuses

- **Where:** `resolveSecretValue` refuses the `oauth_token` namespace
  before any lookup (`internal/cli/secrets.go:208-229` — checked: no
  bypass on the credential-read path; ASCII `envKeyRE`
  (`helpers.go:79`) plus lower-cased prefix matching plus
  reserved-check-first ordering leaves no spelling that both passes
  validation and reaches the keyring/env lookup). But `parseEnvFile`
  (`secrets.go:292`) and `--env` validation check only `envKeyRE`.
- **Assessment:** not a credential disclosure — env-file values come from
  the user's own `0600` file, never from golab's keyring/token store, so
  the control plane cannot be bridged this way. The inconsistency is
  naming collision only: a VM env var literally named `OAUTH_TOKEN` set
  from file contents could confuse VM-side tooling that reads such a
  name. Apply `isReservedSecretName` in `parseEnvFile`/env validation
  for symmetry if touched.

### N-13 — Info — Dockerfile runtime base is commit-tag pinned, not digest pinned (documented, accepted)

- **Where:** `Dockerfile:11-25,50` (builder `golang:1.27.4-alpine@sha256:70bd…`
  and verify `alpine:3.22@sha256:4934…` are digest-pinned; runtime is
  `gcr.io/distroless/static-debian12:nonroot-0170310d…`). The comment
  records why: buildx index-digest resolution failed in CI and floating
  `:nonroot` index digests rotate/get garbage-collected upstream, so the
  immutable-per-commit alias is used with a documented refresh procedure.
  The CI docker job builds the verify stage before any push
  (`.github/workflows/docker.yml`) and smoke-tests the pushed image by
  digest. Residual: a moved commit tag would require registry-owner
  action at gcr.io; risk accepted and documented. (The orchestrator
  record already schedules a commit-tag re-check during packaging polish.)

## 4. B-10/B-12 refactor verdict (prompt-specific check)

- **B-12 shared leaf** (`internal/cli/shared/{exit,shared,deps}.go`):
  move-only. `ExitError` fields became exported out of necessity
  (cross-package aliasing); construction still goes solely through
  `Exitf`/`ExitCausef`/`Usagef`, and `fmt.Sprintf` semantics are
  identical to the deleted definitions (diff-verified). Extracted
  families (`auditcmd`, `logoutcmd`, `compatcmd`) route through the same
  primitives or bare errors; `logoutcmd`'s warnings all redact locally
  and its bare returns reach the root generic case
  (`logoutcmd/logout.go:60-63,90,111`). No redaction was lost in the move.
- **B-10 conversions:** redaction-neutral or improved at every converted
  site inspected (§3, N-03). The one structural caveat is by design and
  pre-existing: anything returned *already* as an `exitError` bypasses
  the generic redactor, which is why the remaining direct-exit class is
  catalogued in N-03 rather than closed by the conversion.

## 5. Supply chain

- `go.mod`/`go.sum` byte-identical since `3d9b024` (empty diff); the only
  new packages are internal (`namecheck`, `cli/shared`, `auditcmd`,
  `logoutcmd`, `compatcmd`). Direct-require justification re-verified:
  29/29 in `DEPENDENCIES.md`, no missing, no extra.
- `govulncheck` remains version-pinned (`GOVULNCHECK_VERSION: v1.9.0`,
  `.github/workflows/ci.yml:20,106-107`) with `go mod verify` and the
  redaction gate in the same job; no `@latest` anywhere in the changed
  workflow pins (all actions SHA-pinned).
- Docker: see N-13. `.dockerignore` still excludes `.env`/artefacts.

## 6. Checked and clean (explicit list, delta scope)

- **Secret type / argv hygiene:** `Secret` rendering unchanged;
  `Reveal()` sites are header/body construction or emptiness checks only
  (contents proxy-token header `contents.go:646`, ssh WS URL
  `sshx/wire.go:53` per protocol design); no token/OAuth value is
  formatted, logged, or placed in argv anywhere in the delta.
  `--mount-drive` is a bool; the Drive path is a constant in
  creation-time paths and `pyRepr`-quoted in the standalone command
  (`automation.go:550`). MCP token env-only (F-01).
- **TLS / endpoint pinning:** zero production `InsecureSkipVerify`
  (grep-clean outside comments); OAuth token/auth URIs pinned as before;
  tokeninfo endpoint is a pinned `https` constant with the bearer in the
  header only and any `access_token` query parameter stripped
  (`utility_extra.go:28,147-149`).
- **`test.v` loopback exceptions (5 sites):** `auth/oauth2.go:211,234`,
  `platform/platform.go:127`, `sshx/keys.go:458`, `cli/ssh.go:72`,
  `update/http.go:153`. Verified the exception cannot trigger in release
  builds by import inspection: the only non-test `"testing"` import in
  the tree is `internal/testutil/fakekernel`, which `cmd/golab` and the
  production packages never import (grep-clean), so no `test.v` flag is
  registered; cobra/pflag never parses the stdlib flag set, so a stray
  `-test.v` argv cannot register it either. Even if reached, the update
  exception yields at most a credential-free fetch to a loopback URL —
  checksum + pinned-identity signature verification (`install.go:108-121`)
  still gates installation. Optional hardening: a CI assertion that
  `testing` is absent from the release binary's dependency closure.
- **State atomicity (incl. new spool/temp files):** all
  `sessions.json`/`settings.json` writes still go through
  `internal/state` (lock + `0600` temp + fsync + rename + dir sync);
  `SettingsStore.Update` is a single-lock read-modify-write and no caller
  re-enters the store from inside the callback (callers inspected:
  `root.go:416`, `config.go:169,189`, `use.go:44`, `update.go:27`,
  `utility_extra.go:268`, `logoutcmd/logout.go:79`); `locked()` timeout
  wraps preserve `errors.Is(DeadlineExceeded)` with lock identity
  (`state.go:141-160,258-274`); corruption still aborts
  (`ErrCorrupt` on empty/null/unparseable, incl. settings
  `loadLocked:314-321`). Spool temps: `os.CreateTemp` is `0600` on Unix
  (inherits the per-user temp ACL on Windows, *inferred* from stdlib
  behaviour); download temps are explicitly `Chmod 0600` + synced +
  atomically renamed. `known_hosts.json` rewrite is temp+`0600`+sync+
  `ReplaceAtomic` under flock (`hostkey.go:273-309`).
- **Host-key store:** `{}`/empty/`null` files are corrupt, never "no
  pins" — both the trimmed-text check and the post-unmarshal empty-map
  check (`hostkey.go:250-269`); only a missing file means no pins; the
  shared fallback identity is gone — an unparsable/host-less proxy URL
  is a hard error with no URL echoed (`hostkey.go:145-156`).
- **Case-fold registry guard:** `validateFile` runs on every load and
  rejects fold-colliding profiles (`account.go:214-240`), and `Add`
  refuses fold collisions (`:311-315`); names are ASCII-only by
  validation (`namecheck.go:22`), so `ToLower` keying is equivalent to
  folding for every name that can exist. A hand-edited colliding
  registry therefore fails closed at next load — it cannot be bypassed
  via direct file edit. (Residual accepted: `profileFor` swallows a
  corrupt-registry error and falls back to invocation-global auth in
  `app.go:352-366` — same-principal file, documented best-effort.)
- **Windows DACL (`platform_windows.go`):** error paths never silently
  succeed inside the implementation (nil descriptor/SID guarded, all
  failures wrapped); SID handling verified against x/sys v0.50.0 module
  source (§1) — `Owner()` returns a heap-copied self-relative descriptor,
  `ACLFromEntries` copies the ACL bytes synchronously, and the
  `runtime.Pinner` is held from before `TrusteeValueFromSID` through
  `SetNamedSecurityInfo`, satisfying the documented pinning requirement.
  Single owner `GENERIC_ALL` ACE with protected (non-inherited) DACL;
  idempotence asserted by the Windows CI test.
- **Updater chain:** fetch → checksum → signature (pinned issuer +
  workflow identity) → SBOM, all before any mutation (`install.go:91-127`);
  flock serialises the swap and `CleanupOld`, timeouts fail clean;
  initial-URL and redirect policies share the exact-host allowlist with
  non-standard-port refusal and userinfo-stripping error text
  (`http.go:42-116,182-192`); archive extraction remains flat-allowlist,
  type-before-name, bounded (`install.go:153-227`).
- **MCP:** cross-origin protection is outermost on `/mcp`
  (`mcpserver.go:302-304`) — browser cross-origin POSTs are rejected 403
  before the bearer check and before any SDK session exists; bearer
  comparison is constant-time (`:332-340`); wildcard/non-loopback bind
  refusals intact (`:398-403`); `/healthz` mounted outside auth reveals
  nothing. (Plaintext-token warning residual: N-09.)
- **Gate scripts (read, not executed):** `check-redaction.sh` scans the
  whole tree (new packages covered) for TLS-verification-disabled settings,
  bearer/proxy literals, provider key prefixes, JWTs, PEM blocks and
  high-entropy assignments, with optional gitleaks/trufflehog layering —
  sound as a deterministic floor (it cannot catch a runtime `%v` of a
  token; that remains the `Secret` type's job, as before).
  `check-paths.sh` requires zero `filepath.` in `contents.go` (verified
  count 0 at HEAD, including the new scanner) and a positive `path.Join`
  in `recursive.go` (present, `:452`). CI green per the record confirms
  both pass at HEAD.
- **Signals:** `signal.Reset` exists only as the stand-alone library
  default (`sshx/lifecycle.go:24-26`, documented never-for-CLI); the CLI
  path passes `OnSecondSignal` (`cli/ssh.go:360`) so the root watcher
  remains sole force-exit owner and its `Notify` channel is never
  unregistered by sshx.
- **Settings/host-key lock timeouts:** house-wide `DeadlineExceeded`
  wrapping with lock identity; no bare-context leak into user messages.

## 7. Residual human-only verification (unchanged, not discharged)

- Live OAuth consent (incl. scope-mode-change re-consent) and Drive
  mount, now including the `--mount-drive` creation-time paths.
- Signed-release proof on the tagged v1.0.0: `golab update --install`,
  `install.sh`, and `install.ps1` on a clean Windows host — specifically
  the HttpClient fallback path on a host *without* `curl.exe`
  (N-04 paths are static-verified only), and the `release.yml` filename
  pin re-proven against Fulcio on the tag.
- Windows DACL behaviour and running-`.exe` self-update on a real
  Windows machine (N-01 error-swallowing sites included); Termux
  DNS/CA shim on a real device.
- Live billable probes of any kind.

## 8. Threat-model note (delta)

New/changed surfaces and their boundaries: (i) `--mount-drive` moves a
browser-consent ceremony into `new`/`run`/`detach` — same
control-plane credential propagation as standalone `drivemount`, now
reachable in contexts that previously could not touch Drive; still
human-consented in the browser, still `pyRepr`-quoted, failures
warn-only. (ii) The streaming scanner trusts the session's proxy
endpoint with unbounded byte counts (N-02) — that endpoint is already
trusted to supply the user's files. (iii) The update lock file beside
the executable is a new predictable writable path in the install
directory (N-05) — write access there was already update-compromising.
(iv) Profile-authoritative auth (N-06) makes the on-disk registry a
stronger authority than the process environment; whoever can write the
config dir already owns the credentials stored there. No new actor or
boundary was introduced beyond these.
