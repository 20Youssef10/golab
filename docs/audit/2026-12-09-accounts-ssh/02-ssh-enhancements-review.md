# SSH enhancements review — scoped review 2 (2026-12-09)

Reviewer: `elite/principal-code-reviewer` (read-only; this file is the only
file written). Baseline: HEAD `cd34d9e`, CI all green per the dispatch record
(`docs/audit/2026-12-09-accounts-ssh/00-record.md:3-5`). No local builds or
tests were run, per the brief; every behavioural claim below is from reading
the code at HEAD, the prior audits named in the brief, and — for the three
library-semantics claims that matter — the pinned module sources in the local
module cache (`golang.org/x/crypto@v0.59.0`, cited as *verified*). Anything
else resting on documented behaviour is labelled *inferred*.

## 1. Verdict

**Approve with notes.** No P0 or P1 defect was found at HEAD. The Wave A
proxy hang (P1-1/B-01) is genuinely fixed, the host-key empty-file reset is
fixed, and the stale-sshd `--force` kill that `docs/CONFORMANCE.md` §2 still
lists as missing is in code and tested. Two P2 residuals should be tracked
before the next release because both spend money or break the exit contract
in narrow but reachable windows: the empty-`--identity` post-allocation
discovery that survived the B-07 fix, and the coexistence of two independent
second-signal escalation mechanisms (root watcher vs sshx handler) whose
interaction is racy by construction. Everything else is P3 or an enhancement
candidate; several candidates in the brief are already handled and are
rejected with evidence in §4.

Severity key: **P0** ship-blocker; **P1** major correctness on a reachable
path; **P2** should-fix-before-release (bounded money/contract impact);
**P3** minor (rare trigger, embedder-only, or test/doc gap).

## 2. Prior-findings status

Verified against current code before re-reporting; fixed items are not
re-opened.

| Prior item | Status at `cd34d9e` | Evidence |
|---|---|---|
| **B-01 / P1-1** proxy bridge hangs past SIGINT/SIGTERM/SIGHUP on blocked stdin | **Fixed**, residual at P3 (abandon semantics, §3 P3-1) | 1 s grace then abandon in `internal/sshx/proxy.go:21,60-71`; regression `TestProxyBridgeCancelWithBlockedStdinReturnsPromptly` (`proxy_test.go:119`). Report-suppression relies on `ctx.Err()` check (`proxy.go:33`). |
| **B-01 fix direction** second-signal escalation in sshx | **Fixed in isolation**, incoherent with root (new P2-2) | `terminationHandler` second signal → `restoreDefaultSignalsHook` (`runner.go:103-118`, `lifecycle.go:18-20`); `TestTerminationHandlerSecondSignalRestoresDefault` (`lifecycle_test.go:146`). |
| **B-03** no signal context outside `run`/`resume` | **Fixed** at root | `signalContext`/`watchTerminationSignals` installed once in `execute` (`internal/cli/root.go:292-344`); first signal cancels, second `os.Exit(130)` (`root.go:295,322-323`). Interplay with sshx is P2-2. |
| **B-07 / F-03** key resolved only after auto-create allocation | **Partially fixed** — explicit `--identity` only; residual P2-1 | `resolveSSHIdentityBeforeAllocation` + `RunWithKey` pass-through (`internal/cli/ssh.go:205-221,268,324`; `runner.go:25-27,52-60`); empty identity returns `(nil, nil)` and resolves inside the runner post-allocation (`ssh.go:206-208`, `runner.go:55`). Tests cover explicit cases only (`ssh_test.go:145,172`). |
| **P2-2 host-key slice** zero-length store resets TOFU (sshx part) | **Fixed**, residual at P3 | Existing empty/whitespace/`null`/invalid file → `ErrCorruptHostKeyStore` (`hostkey.go:59,236-243`); `TestHostKeyEmptyFileIsCorrupt` (`hostkey_test.go:422`). Residual: `{}` (§3 P3-5). |
| **macOS goleak pipeline ignore** (`63f837b`, cli TestMain) | **Acceptable symptom management**; lifecycle enhancement E3 | Narrow single-function ignores in `internal/sshx/testmain_test.go:17` and `internal/cli/testmain_test.go:23`. Verified in module source: `agent.NewClient` starts `pipeline.readLoop`, which exits via `shutdown` when the connection read fails (`x/crypto@v0.59.0/ssh/agent/client.go` `newPipeline`/`readLoop`) — i.e. the goroutine lives exactly as long as the deliberately never-closed agent connection (`agent_unix.go:32-34`, `keys.go:384-392`). |
| **CONFORMANCE §2 SSH gaps**: stale-sshd kill | **Closed at HEAD** (ledger estimate is dated 2026-12-02 and superseded) | Byte-exact constant, kernel always closed, failure tolerated (`internal/cli/ssh.go:21-55`); branch matrix `forceKillApplies` (`ssh.go:60-62`); `TestSSHForceFlagKillsStaleSSHd`, `TestKillStaleSSHDBody`, `TestKillStaleSSHDFailureIsTolerated` (`ssh_test.go:424-573`). |
| **CONFORMANCE §2 SSH gaps**: `test_windows_ssh`, proxy re-invocation | **Still open** (§4 E4/E7) | No `*_windows_test.go` in `sshx` or `cli`; no `TestWindowsProxyCommandQuoting` exists at HEAD (grep: 0 hits — the name in older audit docs is stale); no code generates a `ProxyCommand`/`ssh_config` block (grep `StrictHostKeyChecking` in `internal/`: 0 hits), yet `docs/FAQ.md:238-240` and `CHANGELOG.md:300-303` claim a generated config with `accept-new` exists. |
| **P3-5-adjacent ssh items** (update flock etc.) | Out of SSH scope; the ssh-relevant adjacent item is the goleak cache above | — |

## 3. Defects and risks (severity-ordered)

### P2-1 — Empty `--identity` discovery still runs after allocation

- **Where:** `internal/cli/ssh.go:206-208` (empty returns `(nil, nil)`);
  allocation at `ssh.go:281` via `resolveSSHTarget`; discovery inside
  `internal/sshx/runner.go:55-58`.
- **Trigger:** an auto-create path — bare interactive `golab ssh` with an
  empty session store (`ssh.go:153-160`), or `--proxy-mode -s NAME` with an
  unknown name (`ssh.go:142-150`) — on a host with no usable agent signer and
  no usable `~/.ssh/id_ed25519`/`id_ecdsa` (missing, RSA-only, `.pub`-only
  with no agent, or passphrase-protected with no TTY/agent: the BUG-09
  continue-loop at `keys.go:148-152` ends in `ErrNoSSHKey`). The VM is
  allocated and persisted, then `Run` returns exit 2 and the runtime bills
  until stopped. This is precisely the F-03 spend-before-validation shape,
  narrowed to the empty-identity case; it also breaks the AGENTS.md rule
  “validate keys before any allocation” for the *default* invocation, which
  is the common one.
- **Impact:** bounded unexpected CU spend; discoverable via `golab sessions`.
- **Confidence:** High (direct code read; the explicit-identity tests at
  `ssh_test.go:145,172` prove the pre-allocation path exists only for
  non-empty identity).

### P2-2 — Two independent second-signal mechanisms race; sshx escalation disables the root watcher

- **Where:** root watcher `internal/cli/root.go:292-337` (second signal →
  `os.Exit(130)`, `root.go:295`); sshx handler `internal/sshx/runner.go:103-118`
  (second signal → `restoreDefaultSignalsHook`); the hook is
  `signal.Reset(terminationSignals()...)` (`lifecycle.go:18-20`); dispatch is
  serial in `lifecycle.go:69-77`.
- **Mechanism (verified):** Go’s `os/signal.Reset` “undoes the effect of any
  prior calls to Notify for the provided signals” and its implementation
  (`cancel` in the stdlib source) clears the signal from *every* registered
  channel handler, not just sshx’s. So the sshx second-signal escalation
  silently unregisters the root watcher’s channel (and any `run`/`resume`
  `NotifyContext` channels, `root.go:289-291`) for SIGINT/SIGTERM/SIGHUP.
  Conversely, if the root watcher processes the second signal first it calls
  `os.Exit(130)`, bypassing every deferred cleanup in `execute`
  (`root.go:343-362`: stopSignals, trace flush, agentout close) and in the
  interactive runner (raw-mode/VT restore defers, `session.go:53-63`). Which
  outcome occurs on a given double-Ctrl-C is a goroutine race.
- **Compounding factor:** the sshx dispatch loop calls the handler
  synchronously (`lifecycle.go:72-73`), and the first-signal handler runs
  `teardown.Run(context.Background())` inline (`runner.go:116`) — an
  unbounded-context `--rm` unassign. A second signal arriving during a slow
  teardown sits in the buffered channel (cap 4) unprocessed until teardown
  returns, so sshx’s own escalation cannot fire promptly; in practice only
  the root watcher’s `os.Exit` rescues the user, cutting the unassign
  mid-flight (local record survives, so this fails safe, but the `--rm`
  promise is then “best effort against impatience”, undocumented).
- **Trigger:** double Ctrl-C/SIGTERM during `golab ssh [--rm]` (proxy or
  interactive), especially with a slow control-plane unassign.
- **Impact:** nondeterministic exit path (clean 130 vs killed-by-signal vs
  mid-teardown exit); possible terminal left in raw mode on the forceful
  paths; embedders using `sshx` without the cli root get an escalation that
  is delayed until teardown finishes. Nobody needs SIGKILL any more — that
  part of B-01 holds — but the contract is incoherent.
- **Confidence:** High on the `Reset` semantics (stdlib source read);
  medium on the raw-mode outcome (defers bypassed by `os.Exit` is certain;
  whether the user notices depends on timing).

### P3-1 — Proxy abandonment is safe for the CLI, unspecified for embedders

- **Where:** `internal/sshx/proxy.go:53-73`.
- **Trigger:** ctx cancel while a copy is blocked on unowned stdin (covered)
  or on a full stdout pipe (symmetric case, untested). After the 1 s grace,
  `bridgeProxy` returns 0 leaving the blocked copy goroutine, the
  `wg.Wait` goroutine (`proxy.go:54-57`), and the blocked reader/writer
  alive until they unblock.
- **Impact:** nil in the shipped CLI (process exit reaps everything, and
  `Runner.Run`’s deferred `conn.Close()` runs, `runner.go:71`). For a
  long-lived embedder reusing `Config.Stdin`/`Stdout`, an abandoned
  stdout-blocked copy can still deliver its buffered chunk to the caller’s
  writer *after* `Run` has returned (*inferred* from `io.Copy` semantics),
  and each cancelled proxy session leaks goroutines until the reader
  unblocks. `sshx` is `internal/` today, but AGENTS.md contemplates
  promoting protocol packages; the abandon contract is currently documented
  only in the `bridgeShutdownGrace` comment (`proxy.go:15-21`), which
  assumes process exit.
- **Confidence:** High on the mechanism; exposure is embedder/future-only.

### P3-2 — Agent dial has no bound on the `Signers()` call; first Ctrl-C cannot interrupt key resolution

- **Where:** `internal/sshx/agent_unix.go:21-27` (5 s timeout bounds the
  *dial* only), `agent_windows.go:13-27` + deadline no-ops
  `npipe_windows.go:64-66`; cache at `keys.go:389-415`; `ResolveKeyWithWriter`
  takes no `context.Context` (`keys.go:108`).
- **Trigger:** a stale or hostile `SSH_AUTH_SOCK` endpoint (or wedged
  Windows pipe/Pageant) that accepts the connection and never replies.
  `agent.NewClient(conn).Signers()` blocks in the pipeline `call` with no
  read deadline (verified: pipeline `call` waits on the reply channel; only
  a read error or conn close releases it). The root signal context cancels
  the command ctx, but nothing in `ResolveKey` observes a ctx, and
  `sync.Once.Do` blocks every concurrent caller behind the same dial. The
  user’s only rescue is the second-signal force path (P2-2).
- **Impact:** hang before any allocation (no spend); availability only.
  Unix could set a read deadline — but it must be cleared after `List()`, or
  later signing operations over the same cached connection inherit a 5 s
  read deadline and fail spuriously (*inferred* from the shared pipeline
  connection). Windows cannot honour deadlines on the synchronous
  `ReadFile` pipe at all (`npipe_windows.go:36-45`).
- **Confidence:** High on the unbounded call; medium on real-world trigger
  frequency (requires a wedged agent endpoint).

### P3-3 — `--rm` teardown is bypassed if ctx is already cancelled at `Run` entry

- **Where:** `internal/sshx/runner.go:30-32` returns before the teardown
  defer is installed (`runner.go:42-43`) and before signals are installed
  (`runner.go:48-49`).
- **Trigger:** the root watcher’s first signal lands after
  `resolveSSHTarget` has allocated but before `Runner.Run`’s entry check —
  a millisecond window. `--rm` then never runs; the session persists and
  bills until manually stopped.
- **Impact:** narrow; self-inflicted; session discoverable. P3.
- **Confidence:** High (control-flow read).

### P3-4 — Interactive mode requests a PTY even when stdio is piped

- **Where:** `internal/sshx/session.go:68` passes `wantPTY=true`
  unconditionally from `runInteractive`; contrast `runCommand`
  (`session.go:35-40`), which correctly uses `!piped`. The runner computes
  `piped` (`runner.go:40`) but does not pass it to the interactive path.
- **Trigger:** `echo hi | golab ssh` (no `-- CMD`). A PTY merges remote
  stderr into stdout and applies terminal output processing (e.g. ONLCR),
  so piped output is not byte-exact and binary stdin is mangled (*inferred*
  from PTY semantics; upstream parity for this shape is untested either way).
- **Impact:** correctness surprise on a plausible scripting shape; the
  existing test codifies the current behaviour with a non-TTY reader
  (`terminal_test.go:23-26` expects a `pty-req`), so a fix must update the
  test’s contract consciously.
- **Confidence:** Medium (code certain; desirability inferred).

### P3-5 — Host-key store: `{}` still resets TOFU; fallback identity shares one pin

- **Where:** `internal/sshx/hostkey.go:236-247` (only empty/`null` rejected),
  `hostkey.go:140-145` (unparsable ProxyURL → shared `"colab-runtime:22"`).
- **Trigger:** a pin file truncated to `{}` by an editor/backup tool reads
  as a valid empty map, silently resetting TOFU — the exact B-02 shape one
  step removed. The golab write path never emits `{}` (writes happen only
  after inserting a pin, `hostkey.go:318-319`), so `{}` on disk can only be
  external damage. Separately, any embedder passing a malformed ProxyURL
  shares a single fallback pin across runtimes (mismatch errors, not silent
  trust — fail-closed, hence minor). The `read()` Lstat-then-ReadFile
  sequence (`hostkey.go:214-229`) also lacks the post-open inode recheck
  that `internal/state` performs; residual local-attacker symlink swap
  between check and read (*inferred*, config dir is `0700` by `MkdirAll`).
- **Confidence:** High on `{}` handling; low on exploitability.

### P3-6 — `--accept-host-key` live mismatch exits 1; docs promise exit 2

- **Where:** `docs/USAGE.md:365` (“A mismatch … is a usage error (exit 2)”)
  vs `internal/cli/ssh.go:226-242` (only `HandshakeError`→1,
  `KeyError`→2, `ErrNoSSHKey`/`ErrUnsupportedKeyType`→2; host-key
  mismatch/expectation errors fall into the default exit 1). Exit 2 is
  correct for the *malformed format* case (`ssh.go:260-263`).
- **Trigger:** any live-key-vs-pin or live-key-vs-`--accept-host-key`
  mismatch. Tests assert only non-zero (`ssh_test.go:645-653`,
  `hostkey_test.go:322-420` unit-level), so the drift is unpinned.
- **Impact:** scripting against the documented exit code misclassifies a
  trust failure as a generic failure. Either fix the doc sentence or map
  `HostKeyMismatchError`/`HostKeyExpectationError` to 2 in
  `mapSSHRunError` (my preference: exit 1 is defensible for a runtime trust
  failure; the doc is the cheaper fix — but pick one deliberately).

### P3-7 — `--explain` resolves keys (and may prompt) before printing the plan

- **Where:** `internal/cli/ssh.go:268-280`: identity resolution at line 268
  precedes the explain short-circuit at line 273.
- **Trigger:** `golab ssh --explain -i <passphrase-key>` on a TTY prompts
  for a passphrase, then prints a dry-run plan that promised no side
  effects. Ordering is also budget-before-accelerator on auto-create paths
  (guard at `ssh.go:146,156` runs before accelerator validation in
  `autoCreateSSHSession`, `ssh.go:106-109`) — cosmetic only.
- **Confidence:** High.

### P3-8 — `--force` kill runs against a just-created VM

- **Where:** `internal/cli/ssh.go:287-289` ignores `target.created`; for an
  auto-created runtime there cannot be stale sshd children.
- **Impact:** a wasted kernel attach + up to 10 s (`ssh.go:27,42-55`) on the
  auto-create path. Trivial fix; listed because the same conditional is
  free inside E2’s reordering.

### P3-9 — Test-double gaps that hide real-sshd behaviours

- `fakesshd` accepts **any** public key (`internal/testutil/fakesshd/fakesshd.go:264-267`):
  a signer whose public key does not match the `X-Colab-Ssh-Pubkey` header
  (reachable via the `.pub`-only + unrelated-agent-signer path,
  `keys.go:166-168`) “authenticates” in tests but fails against real sshd.
- `handleSession` returns after `shell`/`exec` (`fakesshd.go:362-393`) and
  never reads further requests, so post-shell `window-change` delivery is
  asserted only via the watcher seam (`resize_unix_test.go:64-69` admits
  this), never end-to-end.
- Global requests are discarded (`ssh.DiscardRequests`, `fakesshd.go:275`):
  no keepalive traffic can be observed (relevant to E6).
- No real-OpenSSH interop test exists for `--proxy-mode` (see E4), and no
  Windows-tagged test exercises the polling resizer, console-close handler
  registration, VT restore, or named-pipe agent — those five files are
  compile-verified in CI cross-builds only at HEAD (grep: no
  `//go:build windows` test files in `sshx`/`cli`).
- Proxy cancel coverage is stdin-blocked only (see the `proxy_test.go`
  regression test); the stdout-blocked direction has no test.

## 4. Enhancement proposals (ranked)

Rejected candidates first, briefly: **connection reuse** — rejected; one
WS+SSH connection per invocation matches upstream and the fire-and-forget
model, and reuse would require a daemon. **Implementing Windows resize** —
rejected as already done: `resize_windows.go:12-33` polls every 250 ms
with change detection (the brief’s “absence” premise is stale); only its
*test* is missing (E7). **Removing the goleak ignores** — rejected without
a lifecycle API (E3); the ignores are narrow and the cached connection is a
documented process-lifetime exception (`AGENTS.md`). **Host-key store
locking rework** — rejected: `flock` + read-modify-write under lock +
`RecordHost` recheck (`hostkey.go:200-211,304-321`) is already race-safe
across processes; only P3-5 tightening is warranted (folded into E7).

### E1 — Unify second-signal ownership (effort M; do first with E2)

- **Gap:** P2-2. **Change:** one owner for escalation. Concretely: (i) sshx
  stops calling `signal.Reset` unconditionally — `terminationHandler` takes
  an `onSecondSignal` callback (default: current Reset behaviour for
  stand-alone library use; the cli passes a callback that records the
  escalation request and lets the root watcher’s single `os.Exit(130)`
  path, or a graceful return, be the only forceful exit); (ii) dispatch
  signals to the handler asynchronously (or run teardown on its own
  goroutine) so a second signal is *observed* during a slow teardown;
  (iii) bound the handler’s teardown context (e.g. 15 s) instead of
  `context.Background()`; (iv) in interactive mode, restore terminal state
  before any forceful exit (register the restore with the escalation path).
- **Tests:** fake-signal channel tests along the lines of
  `root_test.go:29` (`TestWatchTerminationSignals…`) extended to a combined
  root+sshx harness: second signal during a gated teardown returns promptly
  with exactly one escalation; terminal restore count = 1 on the forceful
  path; goleak clean. **Risk:** medium — signal handling races are easy to
  regress; keep the existing `TestTerminationHandlerSecondSignalRestoresDefault`
  semantics for the stand-alone default.

### E2 — Resolve identity (including empty) before allocation, mode-aware (effort S–M)

- **Gap:** P2-1 (+P3-7 ordering, +P3-8 free rider). **Change:** in
  `sshCommand`, move the `--explain` short-circuit first; then always call
  `ResolveKeyWithWriter(identity, …)` (empty included) and pass the material
  via `RunWithKey`; apply a mode-aware signer check — embedded modes
  (interactive/cmd) require ≥1 signer whose public key marshals to the
  `PublicLine` (stronger than today’s length check, and catches the
  `.pub`+unrelated-agent case in P3-9); proxy mode requires only a valid
  `PublicLine` (the external client signs). Skip the stale-sshd kill when
  `target.created`.
- **Tests:** empty-HOME/no-agent auto-create asserts zero `/tun/m/assign`
  POSTs and no persisted session (mirroring `ssh_test.go:145`); encrypted
  default key with no TTY likewise; `.pub`-only default fails pre-allocation
  in embedded mode but reaches dial in proxy mode against `fakesshd`;
  `--explain` with a passphrase key performs no prompt (hook counter = 0).
  **Risk:** low-medium — the mode-aware proxy relaxation changes one
  deliberate Wave A strictness (`ssh.go:213-219`); keep the explicit-identity
  embedded check byte-identical.

### E3 — Bounded, closable agent-signers lifecycle (effort M)

- **Gap:** P3-2 + goleak symptom. **Change:** replace `sync.Once` with a
  mutex-guarded cache holding the signers *and* a closer; bound the initial
  `List()` (Unix: `SetReadDeadline` before, clear after success; Windows:
  run `Signers()` on a goroutine and close the pipe on timeout — closing
  also terminates the pipeline readLoop, verified above); export
  `CloseAgentSigners()` (internal seam suffices today) so tests and future
  embedders can release the connection and re-dial; keep the CLI default
  process-lifetime. Only then consider dropping the `sshx` goleak ignore in
  tests that close; the `cli` ignore can stay with its comment updated.
- **Tests:** fake agent listener that accepts and never replies → resolution
  returns within a bounded time; close-then-resolve re-dials (dial counter);
  goleak check in a test that closes (no ignore needed for that test file
  path). **Risk:** medium on Windows (synchronous pipe I/O; the
  goroutine+close pattern leaks the blocked goroutine until the pipe
  closes — bounded by the close).

### E4 — ProxyCommand interop proof + honest config guidance (effort M; doc half S)

- **Gap:** CONFORMANCE §2 proxy re-invocation / Windows rows; stale FAQ
  claim (§2 table). **Change:** (doc, S) replace the FAQ’s “generated
  config” claim with a manual snippet using
  `StrictHostKeyChecking accept-new` + `UserKnownHostsFile` and a
  correctly-quoted `ProxyCommand golab ssh --proxy-mode -s NAME`, for Unix
  and Windows quoting alike — or implement the generator; do not claim one
  that does not exist. (test, M) skip-if-absent integration test: spawn the
  system `ssh` (present on CI runners) with
  `ProxyCommand` pointing at the built `golab ssh --proxy-mode` against
  `fakesshd`’s SSH-over-WS server, asserting byte-exact exec output and
  `--rm` teardown on SIGHUP-driven disconnect. This is the only test that
  exercises the bridge the way OpenSSH actually drives it.
- **Risk:** low; `fakesshd`’s accepting-any-key callback (P3-9) limits what
  it proves about auth — pair with a stricter callback option keyed to the
  advertised public line.

### E5 — Specify and enforce the proxy-abandon contract (effort S)

- **Gap:** P3-1/P3-9. **Change:** document abandonment on `Runner.Run`
  (callers must not reuse `Stdin`/`Stdout` after a cancelled proxy run
  without expecting possible late goroutine activity); optionally wrap
  `cfg.Stdout` post-abandon so late writes fail fast and the copy exits.
  Add the stdout-blocked cancel test (gated writer) mirroring
  `proxy_test.go:119`, plus a two-sequential-runs embedder-style test.
- **Risk:** low.

### E6 — SSH keepalive for idle interactive sessions (effort M, low priority)

- **Gap:** no SSH-level liveness probe exists: `ClientConfig.Timeout` (15 s,
  `session.go:31`) bounds only connection establishment (verified in module
  source: “maximum amount of time for the TCP connection to establish”);
  `wsConn` deadlines are deliberate no-ops (`wire.go:200-205`); the dialer’s
  30 s TCP `KeepAlive` (`wire.go:65`) covers dead-peer detection at TCP
  level but not a half-open proxy that accepts writes. **Change:** optional
  `KeepAliveInterval` on `sshx.Config` (default 0 = off, or 30 s) sending
  `keepalive@openssh.com` global requests from `runSSH`; repeated failure
  closes the client so a wedged interactive shell unwinds via the existing
  ctx watcher instead of hanging until a keypress.
- **Tests:** extend `fakesshd` to record global requests instead of
  `DiscardRequests`; assert cadence and that a failing responder closes the
  session. **Risk:** medium-low — some servers/proxies dislike global
  requests with `wantReply`; default-off contains it. Ranked last among the
  substantive items: OpenSSH’s own default is also off.

### E7 — Small hardening bundle (effort S each)

- Host-key: treat `{}` as corrupt (P3-5) + test beside
  `TestHostKeyEmptyFileIsCorrupt`; make the fallback identity
  error-only instead of shared, or document it.
- Windows-tagged tests (CI windows runners only) for the polling resizer
  (via the existing `getSize` seam, `terminal.go:39`) and console-handler
  registration (`signals_windows.go:61-65` map), closing the honest part of
  the `test_windows_ssh` gap without pretending a console exists in CI.
- `mapSSHRunError`: pin the exit-code decision for host-key mismatch
  (P3-6) in a table test either way.
- `fakesshd`: opt-in strict auth callback (advertised-key match) and
  post-shell request recording (P3-9).

## 5. Checked and clean

Verified by reading/grep at HEAD; “clean” means no counterexample in the
sampled scope.

- **Proxy bridge normal path:** byte-exact both directions, text frames as
  bytes, close⇒EOF (`proxy.go:39-57`, `fakesshd` echo/text tests
  `proxy_test.go:18,74`); diagnostics to stderr only, redacted
  (`proxy.go:36`); conn close is once-guarded (`proxy.go:29-31`).
- **First-signal path:** cancel-before-teardown ordering
  (`runner.go:115-116`, test `audit_regression_test.go:249`); teardown
  exactly-once under concurrency (`lifecycle.go:44-56`,
  `lifecycle_test.go:21`); `--rm` runs on handshake failure and normal exit
  (`lifecycle_test.go:84,105`) and the deferred teardown is installed
  before key resolution/dial (`runner.go:42-49`) — P3-3’s entry-check gap
  is the only bypass found.
- **Stale-sshd kill:** constant payload (no splicing, `ssh.go:21-23`),
  10 s bound, kernel closed on every path, failures tolerated and redacted,
  chatter stderr-only (`ssh.go:40-55`); upstream branch matrix honoured
  including the hidden cmd-bridge exclusion (`ssh.go:57-62`), tested
  (`ssh_test.go:424-486`).
- **Keys:** RSA rejected in OpenSSH/PKCS#8/SEC1/authorised-key forms with
  guidance (`keys.go:38-52,300-323`); passphrase prompt only on a real TTY
  to the caller’s writer, never echoed (`keys.go:70-97`, tests
  `audit_regression_test.go:212`); loose-permission warning is warn-only and
  Windows-suppressed (`keys.go:229-246`); agent signers filtered to
  supported types before use (`keys.go:417-425`); discovery order
  identity → agent → files as documented in `docs/USAGE.md:372` (the older
  parity matrix omits the agent step — doc nit only); agent dial is
  once-per-process, closing the previous 1–3-per-resolve descriptor leak
  (`keys.go:384-415`), and the test-suppression gate is correctly ordered
  before the Once (`keys.go:406-415`) and inert in release binaries.
- **Host keys:** mismatch fail-closed with fingerprint-only errors;
  `--accept-host-key` decorator can only narrow (never records a
  non-matching fingerprint, never overwrites a stored pin,
  `hostkey.go:107-135`); format validated pre-allocation
  (`ssh.go:260-263`, test `ssh_test.go:659`); store is flock-serialised,
  atomic temp+sync+rename, 0600, additive across pins
  (`hostkey.go:200-321`); nil host-key callback refused rather than
  `InsecureIgnoreHostKey` (`session.go:20-25`); honest client version
  (`session.go:30`).
- **Wire:** token only in the upgrade URL query, query-escaped
  (`wire.go:34-56`); handshake error bodies redacted including a verbatim
  echoed token (`wire.go:89-122`, `errors.go:130-138`); explicit transport
  timeouts (`wire.go:61-77`); status mapping typed, no string-matching of
  codes (`errors.go:69-128`); `B-10` inventory in `internal/cli/errors.go:88-113`
  accurately counts the per-command `exitf` overrides, and
  `mapSSHRunError` (`ssh.go:226-242`) is consistent with it apart from
  P3-6.
- **Session lifecycle:** ctx watcher closes session+client
  (`session.go:102-111`); verified in module source that
  `Session.Wait` closes `stdinPipeWriter` and drains copy errors
  (`x/crypto@v0.59.0/ssh/session.go`), so embedded-mode cancellation does
  not hang on the stdin feeder the way the raw proxy bridge could; exit
  status/signal mapping to 0/N/255/130 matches the documented contract
  (`runner.go:82-88`, `session.go:146-163`, tests `cmd_test.go:15-66`).
- **Command quoting:** one arg = shell line, N args = POSIX `shellquote`
  (`command.go:27-50`); the remote shell is a constant prefix — no user
  string is spliced into VM *code* anywhere in sshx (the `-- CMD` line is
  data for the remote shell, by OpenSSH design).
- **Windows building blocks exist** (compile-verified in CI): polling
  resizer, VT enable/restore, console-close handler registry, named-pipe
  agent with close-on-error, Pageant fallback (`resize_windows.go`,
  `console_windows.go`, `signals_windows.go`, `npipe_windows.go`,
  `agent_windows.go`). Their absence of tests is P3-9, not absence of code.
- **Hygiene:** `gofmt -l internal/sshx internal/cli` clean; no
  `InsecureSkipVerify`, no accept-any host-key escape hatch flag;
  `suppressAgentForTest`/`signalsDisabledForTest` env gates are inert
  without the `test.v` flag (`keys.go:399-404`, `ssh.go:70-75`).

## 6. Commands used

All read-only; no tests or builds run (brief constraint — CI at HEAD is the
test evidence, and no pass/fail claim is made from local execution).

- `git rev-parse --short HEAD` → `cd34d9e`; `git log --oneline -15`;
  `git show --stat 63f837b` (goleak ignore provenance).
- Full reads: `docs/audit/2026-12-09-accounts-ssh/00-record.md`, `AGENTS.md`,
  `docs/05-command-parity.md`, `docs/CONFORMANCE.md` (§1–§6),
  `docs/audit/2026-12-09/03-code-review.md` (P1-1 and context),
  `docs/audit/2026-12-09/04-security-audit.md` (F-03 and SSH-solid section);
  `internal/sshx/{proxy,runner,lifecycle,keys,hostkey,session,config,wire,errors,command,terminal,resize_unix,resize_windows,signals_unix,signals_windows,agent_unix,agent_windows,npipe_windows,console_unix,console_windows,doc}.go`;
  `internal/cli/{ssh,root,errors}.go`;
  `internal/testutil/fakesshd/fakesshd.go`;
  test files `proxy_test.go`, `lifecycle_test.go`, `audit_regression_test.go`,
  `cmd_test.go`, `hostkey_test.go` (empty-file section), `keys_test.go`
  (agent section), `resize_unix_test.go`, `terminal_test.go`,
  `testmain_test.go` (sshx + cli), `internal/cli/ssh_test.go` (identity,
  force, host-key sections).
- Greps: `agentSigners|pipeline|IgnoreAnyFunction` (internal/);
  `ProxyCommand|--proxy-mode|colab-internal-mode|accept-new|StrictHostKey`;
  `KeepAlive|ServerAlive|Timeout:` in sshx; `shellquote|CommandLine`;
  `ssh_config|UserKnownHostsFile|known_hosts`;
  `func Test…SSH|Proxy|HostKey|ResolveKey|Agent|Resize|Termination`;
  `go:build windows` in test files (none); test-function counts per sshx
  test file + `internal/cli/ssh_test.go`.
- Module-source verification (local cache, `golang.org/x/crypto@v0.59.0`):
  `ssh/agent/client.go` (`NewClient`, `pipeline.readLoop`/`shutdown`,
  `Signers`), `ssh/client.go` (`ClientConfig.Timeout` doc,
  `handleGlobalRequests`), `ssh/session.go` (`Wait` stdin-pipe close).
- Stdlib verification: `os/signal` `Reset`/`cancel` semantics in
  `$(go env GOROOT)/src/os/signal/signal.go`.
- `gofmt -l internal/sshx internal/cli` → no output (clean).
- No web/Context7 lookups were needed: every external fact asserted above
  (agent pipeline lifecycle, `signal.Reset` scope, `Session.Wait`,
  handshake timeout scope) is cited to the pinned module/stdlib source
  actually read; remaining behavioural statements are labelled *inferred*.
