# 02 — Bug scan (fresh-eyes correctness hunt, 2026-12-10)

Reviewer: `elite/principal-code-reviewer` (subagent, read-only). Baseline:
HEAD `6c6c9a6` (CI all green per `00-record.md`; that claim is taken from
the record, not re-verified — no local builds or tests were run, per the
brief). Only this file was written. Judged against `AGENTS.md` conventions
and the brief's priority areas (contents `modelScanner`, `cli/shared` +
`compatcmd`/`auditcmd`/`logoutcmd` extractions, B-10 conversions, SSH
signal/agent/keepalive lifecycles, accounts/`app` resolution, runtime/repl/
auth/state P3 fixes, cross-cutting goroutine/context/error hygiene).

## Verdict

**Approve with notes — GO for the v1.0.0 sequence in `00-record.md`,
subject to the companion security scan (#1) also clearing.** No P0, P1 or
P2 defect was found in the sampled scope: every prior P1/P2 from the
2026-12-09 reviews that I re-checked is fixed in code (table below), and
the Wave A–D / remaining-rounds changes hold up under fresh reading. All
new findings are P3 (narrow trigger, embedder-only exposure, cosmetic
output, or malformed-input leniency). None blocks tagging `v1.0.0`; the
P3s should be batched into the first post-1.0.0 fix round. Behavioural
claims are labelled *confirmed-by-reading* where the code path is
deterministic, *inferred* where they rest on documented library semantics,
and *needs-runtime-proof* where only a live run could settle them.

Severity key: **P0** ship-blocker; **P1** major correctness on a reachable
path; **P2** should-fix-before-release; **P3** minor (rare trigger,
embedder-only, cosmetic, or malformed-input only).

## Prior findings re-verified (not reopened)

| Prior item | Status at `6c6c9a6` | Evidence |
|---|---|---|
| B-01/P1-1 proxy hang | Fixed | 1 s grace + abandon, `internal/sshx/proxy.go:21,60-71`; cancel regression test exists |
| B-03 signal context at root | Fixed | `signalContext` installed once, `internal/cli/root.go:298,314`; second signal `os.Exit(130)` (:298) |
| B-07/E2 empty `--identity` post-allocation | Fixed | empty identity resolved pre-allocation, `internal/cli/ssh.go:306` (`resolveSSHIdentityBeforeAllocation` incl. empty), mode-aware signer check :213-233 |
| SSH P2-2 dual second-signal owners | Fixed, documented residual | sshx never `signal.Reset` on CLI path (`OnSecondSignal`, `internal/sshx/runner.go:98-105`, `internal/cli/ssh.go:360`); residual race = P3-9 below |
| SSH P3-3 pre-cancelled `--rm` bypass | Fixed | teardown defer installed before `ctx.Err()` check, `runner.go:69-78` |
| P2-2 zero-length state/settings/host-key reset | Fixed | empty/`null` existing file → `ErrCorrupt` (`internal/state/state.go:314,462`), `refreshBackup` skips empty source (:518-522) |
| P3-1 settings lost updates | Fixed | locked `Update` at all sites; no production `SettingsStore.Save` caller remains (grep: comment only) |
| P3-2/P3-1 token probe resurrection | Fixed | `Delete`/`Save` clear probe cache (`internal/auth/tokenstore.go:204,212,220`), `probeMu` guards the field (:100-120) |
| P3-3 REPL dropped cancel / unjoined exec | Fixed, residual | cancel called on `execDone` and before re-spawn (`internal/repl/tty.go:192-206`); bounded join added (:134-146) — abandon consequence is P3-8 |
| P3-4 kernel busy-spin | Fixed | `interrupt()` nils `ctxDone` **and** `lostChan` (`internal/runtime/kernel.go:186-187`); both lost/reconnect branches funnel through it (:224-242) |
| P3-6 `RuntimeFor` swallowed `Put` | Fixed | failure logged redacted, `internal/app/app.go:536-541` |
| P3-7 retained streaming decode | Fixed (digest path) | hand-written `modelScanner` streams string content; residuals are P3-10 |
| Accounts P1-1 legacy import | Fixed | `importLegacy` gated by `clearsLegacyToken()` (`internal/auth/oauth2.go:604-607`) |
| Accounts P2-1 profile provider/scopes inert | Fixed | `resolveEffectiveAuth` (`internal/app/app.go:328-346`); explicit-flag plumbing via `flagChanged` (`internal/cli/root.go:440-455`) |
| Accounts P2-2 history base | Fixed | `accountHistoryBase(dir)` derives from config dir (`internal/cli/account.go:395-399`), never `d.HistoryDir` |
| Accounts P2-3 factory `PromptWriter` drop | Fixed | factory forwards it (`internal/app/app.go:435`) |
| P3-5 update `replaceBinary` lock | Fixed | `acquireUpdateLock` serialises swap and `CleanupOld` on the same lock file (`internal/update/install.go:64-79,298,381-382`) |

## Findings (severity-ordered; all P3)

### P3-1 — `doctorfix` lock probe blocks indefinitely: `TryLockContext` given `context.Background()`, so it never reports "held" and never times out

- **Where:** `internal/doctorfix/doctorfix.go:62-72` (`DefaultFS().TryLock`),
  contradicting its own comment (:60-61, "with a short timeout") and the
  `FS.TryLock` contract (:41-42, "returns true when another process
  currently holds the advisory lock").
- **Mechanism (verified in module source):** `flock.TryLockContext(ctx,
  retryDelay)` retries until `ctx` is done (`gofrs/flock@v0.13.2`
  `tryCtx`); the 50 ms argument is the retry *interval*, not a timeout.
  With `context.Background()` the `!ok` branch (:68-70) is unreachable:
  the call blocks until the lock frees (then acquires, unlocks, returns
  `false` = "not held") or forever if the holder never releases. The
  command `ctx` is not threaded into the `FS.TryLock` signature, so even
  the root signal context cannot unblock it (second Ctrl-C via the root
  watcher is the only escape).
- **Trigger:** `golab doctor --fix` when a `*.lock` file older than 24 h
  (`staleLockAge`, :187) is *currently* held — `Inspect` calls `TryLock`
  only past that age gate (:195), and `Apply` re-checks before renaming
  (:254). Lock-file mtime is creation time (holders do not refresh it),
  so a >24 h-old lock file newly taken by a live process hits this.
  Holders in-tree hold their locks for milliseconds, so in practice the
  block is usually brief; a wedged/external holder hangs the diagnostic
  indefinitely instead of producing the "lock is now held" skip (:256).
- **Fix direction:** `context.WithTimeout(50–200ms)` around
  `TryLockContext`; map `DeadlineExceeded` to `held=true`. One-line
  change plus a fake-holder test. **Confidence:** High.

### P3-2 — Runtime hook worker is parented to the Attach context; after it cancels, `colab_request`s are silently dropped while the kernel stays usable

- **Where:** `internal/runtime/ws.go:136-138` (`hookCtx` parented to the
  `newConn` ctx, changed from `Background` in Wave D, commit `4f86c91`),
  worker loop :296-312, enqueue-or-drop :276-285 (queue depth 2, :23).
- **Trigger:** an embedder (or future caller) Attaches with a bounded/
  cancellable ctx (e.g. a timeout for resolve+dial), lets it cancel, then
  keeps executing on the returned kernel — nothing in the `Attach`
  contract states the ctx must outlive the kernel. The hook worker exits
  on ctx cancel; `readLoop` still intercepts `colab_request`s, tries the
  2-deep queue, drops with only a `Warn` log, and does **not** fall
  through to iopub. A hook-gated request (drivemount consent, authType
  flows) then hangs the kernel until idle timeout. The same worker also
  cannot abandon a hook already blocked inside `hook(req)` (no ctx is
  passed to hooks), so a human-waiting hook outlives cancellation until
  it returns — documented only as "checked before each task" (:292-295).
- **CLI impact today:** none found — every CLI `RuntimeFor`/`Attach`
  caller passes the command ctx, which lives as long as the kernel is
  used and the kernel is closed before it cancels. Exposure is embedder/
  future-promotion only (`runtime` is a protocol package slated for
  promotion per `AGENTS.md`). **Fix direction:** parent the worker to
  connection `done` only (pre-Wave-D semantics) or document the
  ctx-lifetime requirement on `Attach` and fall through to iopub when
  no worker is alive. **Confidence:** High on mechanism; *inferred*
  embedder trigger.

### P3-3 — `compat` TTL-suppression annotation sits on the parent only; `compat report`/`refresh` still trigger expired-session enforcement

- **Where:** annotation on the parent command only
  (`internal/cli/compatcmd/compat.go:33`); children `report` (:39) and
  `refresh` (:97) carry none. `shared.Suppressed` reads only the executed
  command's annotations (`internal/cli/shared/shared.go:24-26`), and the
  root `PersistentPreRunE` receives the executed leaf command, so
  `golab compat report` runs `checkExpiredSessions`
  (`internal/cli/root.go:193`) — which stops TTL-expired sessions with
  action `stop` (`internal/cli/ttl.go:84-93`, unassign + local delete)
  before a nominally local-only, read-only report. `audit` is unaffected
  (leaf-annotated, `internal/cli/auditcmd/audit.go:29`); `doctor` is a
  leaf itself. Pre-existing before the B-12 extraction (identical shape
  in the pre-move `internal/cli/compat.go` per `git diff bfbd570`) — the
  extraction preserved the bug faithfully.
- **Fix direction:** annotate both children, or walk parents in
  `Suppressed`. **Confidence:** High (*confirmed-by-reading*; cobra passes
  the executed command to inherited `PersistentPreRunE`).

### P3-4 — Sessions-override refusal is bypassed by a whitespace-only `COLAB_SESSIONS_FILE` for named accounts

- **Where:** refusal test trims (`internal/app/app.go:185`,
  `strings.TrimSpace(os.Getenv(...)) != ""`) but the named-account path
  derivation does not (:192, raw `os.Getenv(...) == ""`).
  `platform.SessionsPath` trims and falls back to the default file
  (`internal/platform/platform.go:55-61`).
- **Trigger:** `GOLAB_ACCOUNT=alice COLAB_SESSIONS_FILE="   " golab …`.
  The refusal at :184-187 does not fire (trimmed empty), the derivation
  at :192 also does not fire (raw string non-empty), so
  `sessionsPath == ""` → `state.NewStore("")` →
  `platform.SessionsPath()` → trimmed-empty → `<configdir>/sessions.json`
  — the **default account's** store, silently shared, which is exactly
  the composite the refusal exists to prevent. Requires a deliberately
  whitespace-only env value, hence P3.
- **Fix direction:** use one trimmed emptiness test for both branches
  (and consider rejecting a whitespace-only `--config` likewise).
  **Confidence:** High.

### P3-5 — B-12 alias move renamed a type in `%T` output: `clientErrorEname` now returns `"ExitError"` instead of `"RuntimeError"`

- **Where:** `internal/cli/execution.go:295-305` (denylist contains
  `"exitError"`, the pre-move unexported name in package `cli`). After
  the alias (`type exitError = shared.ExitError`,
  `internal/cli/errors.go:27`), `%T` of the value is `*shared.ExitError`,
  so the extracted name is `"ExitError"`, which matches no denylist entry
  and is returned verbatim as the cell error `ename` (:524;
  also `internal/cli/run.go:208`).
- **Trigger:** a client-side failure already converted to `*ExitError`
  (e.g. via `redactedExecError`) reaching exec/run cell-error rendering:
  structured output shows `"ename":"ExitError"` where the contract
  (upstream `type(e).__name__` parity comment, :292-294) promises
  `"RuntimeError"` for carrier types. Cosmetic/contract only; no test
  pins the old string (grep finds no assertion). **Fix:** add `"ExitError"`
  to the denylist. **Confidence:** High (`%T` semantics are deterministic).

### P3-6 — Timed-out keyring writes are abandoned, not cancelled: a late `Set` can resurrect a superseded or deleted credential

- **Where:** `internal/auth/tokenstore.go:46-77` (`withStringTimeout` /
  `withErrorTimeout` run the keyring call on a goroutine and abandon it
  on timeout — necessary, since go-keyring has no ctx), consumed by
  `Save` (:195-214) and `Delete` (:216-234).
- **Trigger:** keyring `Set` blocks >5 s (wedged D-Bus/Secret Service)
  during a token refresh `Save(A)`; the caller falls back to the file
  tier and returns success. A later `Save(B)` succeeds in the keyring.
  The abandoned goroutine then lands `Set(A)` over `B`. Worse ordering:
  `Save` times out → `logout`/`Delete` removes keyring+file → abandoned
  `Set` lands afterwards → the credential is back in the system keyring,
  and the *next* process's `Load` reads the keyring tier first — logout
  does not stick across processes. Requires a keyring that blocks past
  the timeout yet eventually completes; *inferred*, needs-runtime-proof
  for frequency, mechanism certain. The probe-cache fixes (P3-1/P3-2
  prior round) do not cover this because the write itself lands late.
- **Fix direction:** serialise `Save`/`Delete` per store (mutex across
  the timeout-bounded operations) so a timed-out write's goroutine
  cannot be followed by a contradicting operation until it settles, or
  accept-and-document. **Confidence:** Medium (mechanism High, trigger
  needs a wedged keyring).

### P3-7 — Agent signers are handed out by slice header; `CloseAgentSigners` can close the shared connection under a live holder

- **Where:** `internal/sshx/keys.go:464-481` (`agentSigners` returns
  `agentSignersCache.signers` directly, copied header only, after
  unlocking `:471-475`); `CloseAgentSigners` (:440-450) nils the cache
  and closes the connection the handed-out signers retain.
- **Trigger:** concurrent/interleaved use in one process: resolve keys
  (signers handed to `KeyMaterial`, possibly embedded in an SSH client
  config) → `CloseAgentSigners()` from another goroutine (tests, future
  embedders) → subsequent `Sign` over the closed agent connection
  fails. The CLI never calls `CloseAgentSigners` (documented
  process-lifetime default, :419-433), so CLI impact is nil; the cache's
  `loaded` flag also means a failed first dial (wedged agent) is sticky
  for the process lifetime until an explicit close — pre-existing
  `sync.Once` semantics, now explicit. **Fix direction:** return a copy
  of the slice (elements still share the conn — copy alone does not fix
  close-under-holder; a refcounted closer or a documented
  "no concurrent close" contract would). **Confidence:** High on
  mechanism; embedder/test-only exposure.

### P3-8 — REPL bounded join abandons the execution goroutine after 5 s without logging; the abandon consequence is undocumented

- **Where:** `internal/repl/tty.go:134-146` (join with
  `execJoinTimeout = 5s`, :29-33), return path :147-150, deferred
  `disarmRawMode` (:242-252).
- **Trigger:** SIGINT/SIGTERM (`sigCtx`) while an execution ignores its
  cancelled ctx for >5 s (well-behaved executions join inside the
  runtime's 2 s graceful window, per the const comment). `Run` returns
  anyway; the goroutine may still render into `f.out`/`f.errOut` while
  the caller restores the terminal/closes the kernel. The send to
  `execDone` (buffered 1) cannot block, so the leak is bounded to the
  goroutine finishing its render — but nothing records that abandonment
  happened, and the const comment frames the bound as a join guarantee.
  CLI process exit bounds the harm; embedders reusing the writers see
  late output. Editor goroutine similarly blocks in stdin reads with
  unguarded channel sends (`:346,386-413`, buffer 8) — a
  pre-existing, process-exit-bounded shape noted in the prior review
  and not regressed. **Fix direction:** log on timer expiry; document
  abandonment on `Run`. **Confidence:** High.

### P3-9 — SSH second-signal unification residual: root watcher's `os.Exit(130)` can still win the race and bypass terminal restore; `Runner` reuse breaks the restore gate

- **Where:** composition `internal/sshx/runner.go:98-105`, residual
  documented in-tree (:90-97); root owner `internal/cli/root.go:298`.
  Two termination-signal channels (root watcher + sshx dispatch) both
  receive a second signal; if the root goroutine's `os.Exit(130)` runs
  first, no deferred restore (including `restoreGate`) executes and an
  interactive terminal may be left in raw mode. The unification removed
  the `signal.Reset` incoherence (prior P2-2) and narrowed the window
  to goroutine scheduling latency; it cannot be closed without coupling
  root to sshx terminal state, as the comment says. Separately,
  `terminalRestore` is a single-use gate on the `Runner` value
  (`internal/sshx/config.go:88-92`): reusing one `Runner` for a second
  `Run` makes `set()` fire the new restore immediately (gate already
  done, `internal/sshx/lifecycle.go:87-95`) — terminal restored at
  session start. "Construct a fresh Runner per command" is documented
  (:85), so this is misuse-only. **Confidence:** High on both mechanisms;
  CLI-visible exposure is the narrow raw-mode race only.

### P3-10 — Contents scanner: malformed-input leniency bundle and error-chain loss (no legit-payload defect found)

No defect was found for well-formed Jupyter payloads (chunk boundaries,
escape-at-buffer-edge, spool seek/replay, surrogate pairs — see
Checked-and-clean). The residuals are all malformed-server-only:

1. **Trailing data accepted.** `decodeModel` returns at the closing `}`
   without checking EOF (`internal/contents/contents.go:880-883,917`);
   `Model.UnmarshalJSON` (:721-728) therefore accepts
   `{"name":"a"}garbage` where `encoding/json.Unmarshal` (the previous
   implementation) rejected it. Reachable via direct `UnmarshalJSON`
   callers; directory-entry decoding goes through stdlib `Decode` first
   (:1627) and is unaffected.
2. **Mismatched brackets in captured raw content.** `captureRawValue`
   counts depth without matching bracket types (:1426-1435): `[1,2}`
   terminates the capture early. The captured bytes then fail stdlib
   decoding in `applyContent`, so failure is still loud — but the error
   surfaces late and misattributed.
3. **Duplicate-key semantics are first-wins for `content` but
   last-wins elsewhere, and a leading `null` content does not count.**
   Second `content` is discarded (:955-958, documented :794-796), but
   `content:null` leaves `handled=false` (:967-975) so a following
   content wins; duplicate `format` overwrites `m.Format` while content
   already streamed under the earlier format (:847-851); `readTimeField`
   `null` leaves the previous value instead of clearing (:1241-1250),
   and unparsable times are silently tolerated (:1261-1264).
4. **Bare-token leniency.** `skipValue`'s default branch accepts any
   delimiter-terminated token unchecked (:1362-1365); `readSizeField`
   accepts `+5` via `ParseInt` (:1228) though invalid JSON.
5. **Error-chain loss on truncation/timeout.** `next()` converts
   underlying read errors (including ctx deadline during the 2-minute
   request window) into the string `"contents: truncated JSON string"`
   (:1531-1534), and `readHex4` similarly (:1455-1458);
   `errors.Is(err, context.DeadlineExceeded)` no longer reaches callers
   through `ReadStream`'s `%w` wrap (:309). Exit mapping is generic-1
   either way, so impact is diagnosability only.

**Fix direction:** post-object EOF check in `UnmarshalJSON` path only;
bracket-type stack in `captureRawValue`; `%w`-wrap underlying read
errors. **Confidence:** High (code-read); trigger requires a malformed
or hostile contents endpoint — the user's own authenticated proxy — so
robustness/diagnosability, not security.

### P3-11 — Detach manifest-failure message double-prefixes `[colab]` (pre-existing, not a B-10 regression)

- **Where:** `internal/cli/detach.go:166` returns
  `fmt.Errorf("[colab] detached run %s started …: %w; …", …)` to the
  `RunE`; root `mapError` generic case re-adds the prefix
  (`internal/cli/errors.go:188`), printing `[colab] [colab] detached run …`.
  Present since `8326ed4` (message gained the prefix when the teardown
  was added; verified via `git log -L`). It is the only bare returned
  error in `internal/cli` carrying a literal `[colab]` prefix (grep,
  checked). Cosmetic; trigger is a local manifest write failure after
  the launcher cell was accepted. Adjacent note: the `%w` chain means a
  corrupt-manifest error (`state.ErrCorrupt`) would be claimed by
  `mapError`'s corrupt case (:185-186) and the detached-run context
  lost — same remedy. **Fix:** drop the literal prefix (B-10 shape).
  **Confidence:** High.

### P3-12 — `profileFor`/`profileForInDir` swallow every registry error, including corruption, and silently downgrade to invocation-global provider/scopes

- **Where:** `internal/app/app.go:352-381`; resolution fallback
  `resolveEffectiveAuth` nil-profile path (:325-327,346).
- **Trigger:** factory resolution for a named account when the registry
  at the factory's `configDir` is corrupt or newer-schema: `Get` fails →
  `nil` profile → global `--auth`/`COLAB_AUTH` silently wins, while the
  factory still stamps the *named* account's keyring user/token file
  (:430-431) — a token can be stored under a provider the profile does
  not claim. In the CLI flow `app.New` constructs the registry first and
  fails loudly on corruption for the active account, and clear-by-profile
  passes an explicit override that wins regardless (:338-340), so the
  reachable surface is the factory with a divergent `configDir`
  (injected deps/tests). **Fix direction:** distinguish `ErrNotFound`
  (fallback) from corruption (propagate). **Confidence:** Medium
  (mechanism High; CLI reachability low).

## B-10 conversion spot-audit (J2 commit `ff2b80c`)

Sampled by reading the diffs (`git log -p` equivalents via
`git diff ff2b80c^..ff2b80c`) for `files.go`, `account.go`, `agentout.go`,
`bundle.go`, `session.go` (`mapAssignFailure`), `ssh.go`
(`mapSSHRunError`), `errors.go` inventory, plus `bfbd570` (logout batch).

- **Message/code preservation:** converted sites strip exactly the
  `"[colab] "` prefix and the `logx.Redact(...)` call (redaction moves to
  `mapError` generic case, `internal/cli/errors.go:188`); `errors.New(
  "prefix: " + err.Error())` concatenation avoids `%!verb` artifacts and
  `errorlint` `%s`-on-error. The ×4 remaining `return exitf(1` sites match
  the inventoried classes (silent-code ×3: `internal/cli/automation.go:174`,
  `doctor.go:87`, `init_gcp.go:146`; `redactedExecError` fallback
  `internal/cli/execution.go:315`). Tuple-return `exitf(1` sites
  (`env.go` ×3 per inventory) are `*ExitError` passthroughs in `mapError`
  (:136-139) — no double mapping.
- **Double-prefix:** none found in converted sites. The one offender is
  pre-existing and unconverted (P3-11). `mapSSHRunError`'s
  `HandshakeError` branch returns `he.Message` bare (no `[colab]` in
  `ExplainHandshakeFailure` output, `internal/sshx/wire.go:107-111`), and
  its `KeyError` branch stays `exitf(2,…)` so the type's own `[colab]`
  prefix (`internal/sshx/errors.go:150-154`) prints exactly once via
  passthrough.
- **`%w` chains tests rely on:** no converted site dropped a `%w` the old
  code carried (`git diff` shows no removed `%w` lines in the J2 cli
  hunks); old `exitf(1, …, Redact(err))` sites carried no chain either, so
  flattening is parity. Sites needing typed routing (`ErrTooManyAssignments`,
  corrupt, session-lost) are intercepted by `mapError`'s typed cases
  before the generic one *only if* the chain survives — converted
  `mapAssignFailure` deliberately returns the bare long text, which lands
  in the generic case with identical wording (both strings compared).
- **`redactedExecError` interplay:** unchanged and safe — it maps first,
  then rebuilds `exitf(ee.Code, redacted)` (`execution.go:309-316`);
  bare converted errors entering it get exactly one prefix from
  `mapError`. (Its rebuild drops `ee.Cause`; pre-existing, no caller
  found relying on the cause through this path — noted, not a finding.)

## Checked and clean (auditable absences in sampled scope)

- **Contents scanner, legit payloads:** chunk-starting-with-quote/backslash
  regression (`a0a654d`) is fixed and present (`idx >= 0`,
  `contents.go:1538`); escapes split across buffer fills are safe
  (`readHex4` reads byte-wise through `bufio`, :1452-1466);
  high-surrogate peek cannot spuriously fail on short underlying reads —
  `bufio.Reader.Peek(6)` loops `fill()` until 6 bytes or EOF (verified in
  GOROOT source), and any <6-byte remainder genuinely cannot hold a low
  surrogate; literal control-character rejection (:1542-1546) matches
  `encoding/json` (valid producers always escape `<0x20`; escaped forms
  take the escape path, not the literal run); spool seek/replay
  (`:887-911`) seeks before replay, uses the final format, and
  `defer spool.close()` removes the 0600 temp on every path including
  mid-copy errors; `size`/`writable`/time parsers match stdlib behaviour
  for well-formed values; directory entries decode via stdlib into
  `[]Model` whose `UnmarshalJSON` re-enters the scanner safely
  (:1625-1631); invalid-UTF-8 preservation on the text path is documented
  (:1499-1502) and strictly less lossy than the old coercion.
- **CLI extraction (`shared`/`compatcmd`/`auditcmd`/`logoutcmd`):** single
  registration each — `logout`/`audit`/`compat` `Use:` strings occur once
  in `internal/` (grep), registered only from `internal/cli/register.go:26,28,38`;
  no root-level duplicates remain (the J1-noted duplication is gone).
  Deps context key exists exactly once (`internal/cli/shared/deps.go:15`),
  `cli.WithDeps`/`depsOf` delegate (`internal/cli/root.go:34-46`).
  `exitError` alias identity is sound (`errors.As` with `**exitError`
  matches `shared.Exitf` values; fields exported per the leaf contract).
  Moved-file diffs vs pre-move versions (`bfbd570`, `ff2b80c`) show only
  package/imports/accessor renames — no flag shadowing, no behaviour delta
  in `compat.go`/`audit.go`/`logout.go` bodies.
- **SSH lifecycles:** async first-signal teardown joins correctly —
  `sync.Once.Do` blocks the deferred `Run(Background)` until the
  signal-goroutine's bounded (15 s) invocation finishes
  (`runner.go:69,180-188`); `restoreGate` proof holds (waiters hold refs
  via the registry — see nbPathLocks pattern below; concurrent `restore`
  callers wait on `finished`, `lifecycle.go:101-123`; no-op restore with
  no registration does not consume the gate, so pre-raw-mode second
  signals cannot strand the restore); pre-cancelled entry honours `--rm`
  (P3-9 table row); proxy abandon contract is documented on `Run`
  (`runner.go:25-36`) including late-delivery caveat; keepalive loop
  (`internal/sshx/session.go:210-231`) exits promptly after `runSSH`
  returns — `done` close plus `client.Close()` unblocks a pending
  `SendRequest` (verified in `x/crypto@v0.59.0` mux source:
  `globalResponses` is closed on transport teardown, returning `EOF`);
  agent cache `loaded` distinguishes dialled-empty from not-dialled
  (`keys.go:428-433`); Unix list deadline is cleared after success
  (`agent_unix.go:53` — the unchecked clear is benign on a live conn);
  Windows bounded-list goroutine reports to a buffered channel and exits
  when the pipe close breaks its read (`agent_windows.go:46-67`).
- **Accounts/`app`:** precedence plumbing verified end-to-end (env-seeded
  default `Changed=false` → profile wins; explicit flag → flag wins;
  override → wins over both, `app.go:328-346`); `flagChanged` checks all
  three flag sets sharing the same `pflag.Flag` (`root.go:440-455`);
  `CurrentAccountName` nil/env/registry chain is nil-safe and matches
  `app.New` precedence (`internal/app/session_default.go:39-71`);
  `RemoveLocalState` default branch deletes flat files at the history
  base root and spares named subdirectories (`internal/account/cleanup.go:56-69`);
  removal warns before clearing and surfaces store-read errors
  (`internal/cli/account.go` remove flow, verified by reading).
- **Runtime:** `lostChan` re-capture after successful reconnect
  (`kernel.go:246`) plus nil-ing on both interrupt funnels leaves no
  spin path; generation swap is lock-ordered (`writeMu` → `stateMu`,
  `ws.go` `startGen`/`send`); hook queue is bounded (2) with drop+warn
  rather than unbounded goroutine growth (the drop itself is P3-2);
  reconnect budget/interval bounds are honoured with `c.done` checked
  before redial.
- **Auth:** `probeMu` is never held across keyring I/O or `probeOnce.Do`,
  so no lock-order inversion with `sync.Once` exists; `available`/
  `probeErr` are only read after `probe()` returns (happens-before via
  `Once`); `Save`/`Delete` invalidation is complete for the cache itself
  (the late-write landing is P3-6).
- **State/settings:** `Update` callers (9 sites) never call back into the
  store from `fn` (read all: `config.go`, `use.go`, `root.go`,
  `update.go`, `utility_extra.go`, `logoutcmd/logout.go` — simple field
  writes only); the `configSet` probe-copy discard is safe because every
  `set` closure is a pure parse of the supplied string
  (`internal/cli/config.go:41-95`), so probe success ⇒ in-lock success;
  legacy `update_url` migration handles case-insensitive scheme/host,
  trailing slashes and surrounding whitespace, leaves custom URLs and
  path-case variants untouched (`state.go:336-365`);
  `locked()` wraps `DeadlineExceeded` with path identity at **all seven**
  sites (`state`, `auth/tokenstore`, `history`, `sshx/hostkey`, `update`,
  `cost`, `account`) preserving `errors.Is` — the command-ctx
  `context.Canceled → 130` mapping (`errors.go:183-184`) is unaffected
  because lock contexts are internal 10 s Background-derived timeouts,
  and `doctorfix` is the sole `TryLockContext(Background)` outlier (P3-1).
- **`nbPathLocks`:** delete-while-waiting is impossible — waiters
  increment `refs` under the registry mutex *before* blocking on
  `entry.mu` (`internal/mcpserver/nbtools.go:49-58`), and the unlock
  closure decrements only after `entry.mu.Unlock` (:59-70); a joiner
  arriving between unlock and decrement raises `refs` above zero under
  the same mutex, so the entry survives until the last user. Both call
  sites `defer unlock()` exactly once (:179,208).
- **Cross-cutting greps (non-test `internal/`+`cmd/`):** no
  `TODO`/`FIXME`/`XXX`/`HACK` markers (sole grep hit is the literal
  `\uXXXX` in a comment, `contents.go:1497`); no `time.Sleep` in
  production code (only `internal/testutil/fakekernel`); `go func`
  launches inventoried — every new-code launch has a join, bound, or
  documented abandon (proxy graced, keepalive `done`-closed, hook worker
  ctx/done-closed, resize watcher ctx+done, REPL exec buffered-send);
  `context.Background()` remaining uses are bounded timeouts, fresh-ctx
  teardowns with timeouts in the callee, or the P3-1 outlier;
  `_ =` discards in new code are close/remove/cleanup best-efforts or
  documented non-fatal (spool seek is checked; agent deadline-clear
  noted above).

## Sampling statement (honest coverage)

Read in full: `internal/contents/contents.go` (1,737 lines),
`internal/cli/shared/{shared,exit,deps}.go`, `internal/cli/compatcmd/compat.go`,
`internal/cli/auditcmd/audit.go`, `internal/cli/logoutcmd/logout.go`,
`internal/cli/errors.go`, `internal/sshx/{runner,lifecycle,proxy,keys,session,agent_unix,agent_windows,config}.go`,
`internal/auth/tokenstore.go` + `logout.go`,
`internal/state/state.go`, `internal/account/cleanup.go`,
`internal/mcpserver/nbtools.go` (lock section), `internal/doctorfix/doctorfix.go`.
Read in the stated parts: `internal/app/app.go` (resolution/factory/
override sections + `session_default.go` full), `internal/cli/{root,ssh,account,config,execution}.go`
(relevant sections), `internal/runtime/{kernel,ws,runtime}.go`
(execute loop, generation/hook lifecycle), `internal/repl/tty.go`
(Run loop + editor sends). B-10 audit: `git diff` hunks for six files +
inventory recount by grep, not all 76 sites line-by-line.
Deliberately not deep-read: contents upload paths beyond the decode
surface, `internal/cli` command bodies outside the named extractions,
`internal/update` beyond lock usage, Windows-only sshx files beyond the
agent pipe (read for the bounded-list pattern), and all test files beyond
test-name/behaviour spot checks. Absences claimed above are
"no counterexample in sampled scope," not tree-wide proofs. No tests were
executed (read-only, no-build constraint); items needing a live keyring,
agent, or terminal are labelled *inferred*.

## Commands run

- `git log --oneline -30` / `git show --stat` + targeted `git log -L` and
  `git diff` for `ff2b80c`, `bfbd570`, `4f86c91`, `a0a654d` (B-10 sites,
  extraction moves, hook parenting, detach prefix provenance); pre-move
  file diffs for `compat.go`/`audit.go`/`logout.go`.
- Grep hunts (non-test unless noted): `TODO|FIXME|XXX|HACK`,
  `context.Background()`, `time.Sleep`, `_ =` discards in named packages,
  `go func`, `return exitf(1`, `[colab]` literal errors,
  `SettingsStore.Save` callers, `TryLockContext` sites, `Use:` duplicates
  for `logout`, `clientErrorEname` callers, `%T` type-name assumptions.
- Module/GOROOT source verification (read-only): `bufio.Reader.Peek`
  fill loop; `golang.org/x/crypto@v0.59.0` ssh mux `SendRequest` close
  semantics; `github.com/gofrs/flock@v0.13.2` `tryCtx` retry-until-ctx-done.
- No builds, no tests, no network calls. This report is the only file written.
