# 03 — Principal code review (workstream 3, 2026-12-09)

Reviewer: `elite/principal-code-reviewer` (subagent, read-only).
Baseline: HEAD `3d9b024`, working tree at `/data/data/com.termux/files/home/golab`.
Judged against `AGENTS.md`: typed errors (no string-matching), explicit HTTP
timeouts, stdout/stderr discipline, `path` vs `filepath`, test-first culture,
lock + temp + fsync + rename state writes, corrupt-file-aborts-never-resets.

## Verdict

**Request changes — conditional no-ship.** No P0 was found: there is no
evidence of credential leakage, silent data corruption on the main paths, or a
verification bypass in the updater, and the invariant machinery (typed errors,
bounded HTTP, atomic state writes, sigstore verification) is genuinely in
place. However, one P1 hangs the SSH proxy bridge past SIGINT/SIGTERM until
the process is SIGKILLed, and three P2s (interrupt handling around billable
allocation, zero-length state files silently resetting the session store and
its backup, and optimistic chunked-upload verification) should be fixed or
explicitly accepted with tracked backlog items before release. Everything
else is P3 polish. I did not run the test suite (parallel-agent constraint),
so green-test claims below are code-reading claims, not executed proof;
items that need runtime confirmation are labelled as such.

Severity key: **P0** ship-blocker (security/data loss); **P1** major
correctness (hang, crash, wrong result on a reachable path); **P2**
should-fix before release (narrow trigger or bounded money/data impact);
**P3** minor (rare trigger, small leak/loss, embedded-use only).

---

## Findings (severity-ordered)

### P1-1 — SSH proxy bridge ignores cancellation while stdin/stdout is blocked; process hangs until SIGKILL

- **Where:** `internal/sshx/proxy.go:31-54` (`bridgeProxy`), driven by
  `internal/sshx/runner.go:16-70` and `internal/sshx/lifecycle.go:53-77`.
- **Trigger:** `golab ssh --proxy-mode` (or any `ModeProxy` run) with stdin
  held open and no data flowing — e.g. run manually in a terminal, or under
  OpenSSH in the window after SIGHUP/SIGINT but before the parent closes the
  pipes. The signal handler cancels `runCtx` and runs `--rm` teardown, then
  `bridgeProxy` selects `ctx.Done()`, closes the WebSocket conn, and waits
  `<-done` for both `io.Copy` goroutines. Closing the conn unblocks the
  conn→stdout copy, but the stdin→conn copy is blocked in `Read` on
  `cfg.Stdin` (an `*os.File` the bridge does not own and never closes), so
  `wg.Wait()` never returns. Repeat SIGINTs do not help:
  `InstallTerminationSignals` keeps calling the same handler (cancel +
  already-consumed `sync.Once` teardown), and `signal.Notify` suppresses
  Go's default kill behaviour for exactly those signals. The symmetric case
  (copy blocked writing to a full stdout pipe whose reader has stopped)
  hangs the same way.
- **Impact:** `Ctrl-C`/`SIGTERM`/`SIGHUP` appear to do nothing; the user
  must `kill -9`. In `ProxyCommand` use, OpenSSH's own teardown eventually
  closes the pipes and the process exits, which masks the bug in the common
  path; direct terminal use hits it deterministically.
- **Fix direction:** On the `ctx.Done()` path, close the conn and return
  without waiting indefinitely for the stdin copy (accept that the blocked
  reader goroutine dies with the process), or impose a short grace period
  before returning. Add second-signal escalation (restore default handler
  on a second signal) in `terminationHandler`. Add a regression test:
  cancel with a gated stdin reader held open — the existing
  `TestProxyBridgeByteExact` (`proxy_test.go:22,54-71`) only ever unblocks
  stdin via the gate, never via cancellation, which is why this is untested.
- **Confidence:** High on the mechanism (blocking `io.Copy` from an
  uncloseable source cannot be interrupted by closing the destination);
  labelled **inferred** from code + `io.Copy` semantics, not runtime-
  reproduced (read-only constraint).

### P2-1 — No signal-derived context outside `run`/`resume`: interrupting billable allocation can orphan a VM with no local record

- **Where:** `cmd/golab/main.go:11` passes `context.Background()` as the
  root context; `signal.NotifyContext` is installed only in
  `internal/cli/run.go:416` and `internal/cli/resume.go:55` (package-wide
  grep). Allocation callers on the Background-rooted context include
  `new` (`internal/cli/session.go:220`), ssh auto-create
  (`internal/cli/ssh.go:116` via `createSession`), detach
  (`internal/cli/detach.go:119`, a plain `WithCancel` with no signal
  source), bundle-verify (`internal/cli/env.go:263`) and capacity-wait
  (`internal/cli/waitcapacity.go:75`). The compensating unassign in
  `createSession` reuses the caller's ctx (`session.go:135`), and the
  Public-API cancel cleanup (`internal/colabapi/public.go:282-301`) is
  unreachable from those commands because nothing ever cancels their ctx.
- **Trigger:** User presses Ctrl-C / sends SIGTERM during the seconds-long
  Assign POST of `golab new`, `golab ssh` (auto-create) or `golab detach`.
  Go's default disposition kills the process instantly: no deferred
  teardown runs, and if the server-side POST lands, a billable runtime
  exists with no entry in `sessions.json` and no local name to stop it by.
  On the tunnel plane even a cancelled ctx would not reconcile (see
  `client.go:533-535`: non-timeout errors return without `reconcileFinal`).
- **Impact:** Orphaned billable VM until Colab-side expiry; the user has
  no session record pointing at it. Narrow window (interrupt must land
  during allocation), hence P2 not P1. The same root cause means Ctrl-C
  during `exec`/`sync` skips deferred cleanup generally (kernel close,
  watcher goroutines); `run`'s treatment shows the intended pattern.
- **Fix direction:** Install `signal.NotifyContext` once at the
  `cli.Execute` root (with second-signal force-exit), so every command's
  ctx is cancellable; in `createSession`, run the compensating unassign
  on a fresh bounded Background-derived ctx (as `teardown(...)` callers in
  `run.go`/`env.go` already do); consider a background-ctx reconcile on
  the tunnel cancel path mirroring `reconcileFinal`.
- **Confidence:** High (grep-verified absence + call-site reading).

### P2-2 — Zero-length state/settings/host-key files read as "empty store", and the next write overwrites the `.bak` backup with the empty file

- **Where:** `internal/state/state.go:372-374` (sessions: empty → empty
  map), `state.go:289-292` (settings: empty → defaults),
  `internal/sshx/hostkey.go:226-228` (known-hosts: empty → no pins);
  backup destruction at `state.go:405-418` (`refreshBackup` removes `.bak`,
  then hard-links the *current* file) called from `writeJSON`
  (`state.go:456-458`) before every replace. A file containing literally
  `null` takes the same path for sessions (`schema.go:53-79` decodes to an
  empty map).
- **Trigger:** `sessions.json` truncated to 0 bytes (disk-full editor,
  interrupted legacy/Python write, `truncate`, filesystem corruption).
  `golab sessions` then reports an empty store instead of
  `ErrCorrupt`; the next `golab new`/`Put` succeeds and, via
  `refreshBackup`, first copies the 0-byte main file over the last good
  `.bak` — destroying the only recovery copy that `auditsec`'s own
  remediation text (`internal/auditsec/auditsec.go:243`) tells the user to
  restore from. For the host-key store the consequence is worse: a
  truncated known-hosts file silently resets TOFU trust, so the next
  connection pins whatever key is presented as first-use.
- **Impact:** Total silent loss of all local session records plus their
  backup, contradicting the `AGENTS.md` invariant "a corrupt file aborts,
  never resets" (non-empty corrupt JSON *does* abort correctly —
  `state.go:378-380`). Orphaned remote VMs then have no local handle.
- **Fix direction:** Treat a zero-length (or `null`) *existing* file as
  `ErrCorrupt` (missing file alone means empty/defaults); as defence in
  depth, skip `refreshBackup` when the existing file is empty, and check
  the `refreshBackup` remove-then-link window (crash between leaves no
  `.bak`). No existing test pins the empty-file behaviour (grep of
  `internal/state/*_test.go` finds none), so this reads as unintended.
- **Confidence:** High on behaviour (direct code read); trigger requires
  prior external truncation.

### P2-3 — Chunked-upload success is trusted when the server reports no size (needs runtime proof)

- **Where:** `internal/contents/contents.go:522-542` (`verifyRemoteSize`):
  "only a server that reports no size stays optimistic" — `m.Size == nil`
  returns nil error for the >75 MiB multi-chunk path
  (`writeChunks`, `contents.go:394-471`). The code itself flags this:
  "A live GET/SHA-256 probe … remains HUMAN REQUIRED" (`contents.go:518-519`).
- **Trigger:** Upload a file larger than one request (`chunk:-1` finalised
  path) to a contents server whose model omits `size`. Any silent
  server-side truncation (partial chunk storage, finalise racing a
  disconnect) is reported to the user as a complete upload; `golab sync`
  would then record the local hash against a remote file that does not
  match, and later syncs may skip re-uploading it.
- **Impact:** Silent remote truncation / hash-manifest poisoning on the
  large-file path only. Small files use the atomic single-shot `chunk:1`
  PUT and are unaffected.
- **Fix direction:** Human-run the live probe the code asks for; until
  then, treat missing size on the chunked path as an incomplete upload
  (or at minimum surface a warning), rather than optimistic success.
- **Confidence:** Medium — the optimistic branch is certain; whether
  Colab's proxy omits `size` in practice is **needs runtime proof**.

### P3-1 — Settings read-modify-write is not atomic: concurrent processes lose updates

- **Where:** `SettingsStore.Save` locks only the write
  (`internal/state/state.go:301-306`); every caller does an unlocked
  `Load` → mutate → `Save` across separate lock acquisitions:
  `internal/cli/config.go:143-181`, `use.go:39-44`, `logout.go:59-65`,
  `update.go:20-34` (`persistUpdateCheck`), `root.go:330-337`
  (auto-update notice callback).
- **Trigger:** Two golab processes interleave (e.g. `golab use X` in one
  terminal while an auto-update notice persists `LastCheck`/`LatestVersion`
  from another): the second `Save` writes its stale snapshot, silently
  reverting the first process's change. Sessions do not have this problem
  (`Store.Put` re-reads under the lock, `state.go:201-209`).
- **Impact:** Lost setting updates (`default_session`, `update_url`,
  throttle stamps revert). No corruption — the file stays valid.
- **Fix direction:** Add a locked `Update(fn func(*Settings))` method to
  `SettingsStore` (mirroring `Store.Put`'s read-under-lock) and migrate
  the five call sites.
- **Confidence:** High.

### P3-2 — Clearing the token does not clear the tiered store's cached probe bytes; in-process `Load` resurrects the cleared token

- **Where:** `internal/auth/tokenstore.go:94,115,147-154` (`probeData`
  cached by `probe()`, consumed and nilled by the first `Load`),
  `tokenstore.go:185-200` (`Delete` never nils it),
  `internal/auth/logout.go:90-119` (`ClearToken` calls `probe()` then
  deletes keyring + file tiers, but leaves `probeData` populated).
- **Trigger:** In one process: construct provider → `ClearToken` (logout)
  → `Load`/`HTTPClient` again. `Load` returns the pre-clear `probeData`
  bytes instead of reporting no credential, so a long-lived embedder
  (library use, REPL-style host) "logs back in" with the revoked-from-disk
  token and `save()` may re-persist it. The CLI `logout` command is its
  own short-lived process, so CLI users are unaffected.
- **Impact:** Logout does not stick within a reused provider instance.
- **Fix direction:** Nil `probeData` in `Delete` and at the end of
  `ClearToken`'s tiered branch (ideally route `ClearToken` through
  `Load`/`Delete` semantics so the cache is consumed consistently).
- **Confidence:** High on the mechanism; exposure is embedder-only.

### P3-3 — REPL execution lifecycle: per-submit cancel func dropped, and `Run` returns without joining the execution goroutine

- **Where:** `internal/repl/tty.go:177-185` — `ec, cancel :=
  context.WithCancel(sigCtx)`; `cancel` is stored in `execCancel` but the
  `execDone` case sets `execCancel = nil` without calling it, so the
  child context accumulates in the parent's child set for every submitted
  line in a long session. `tty.go:128-135` — on `sigCtx.Done()` with an
  execution running, `Run` cancels and returns immediately; the execution
  goroutine (`tty.go:179-182`) may still be rendering into
  `f.out`/`f.errOut` while the deferred `disarmRawMode` restores the
  terminal and the caller closes the kernel. The editor goroutine
  (`tty.go:301-336,338-475`) similarly blocks on stdin reads and on
  unguarded `ch <-` sends (buffer 8) with no ctx select.
- **Trigger:** Long interactive REPL session (context map grows per
  submission); SIGINT/SIGTERM mid-execution in an embedded host that
  keeps using the writers/kernel after `Run` returns.
- **Impact:** Slow memory growth in-session; render-after-restore
  garbling and possible writes to closed writers in embedders. CLI
  process exit bounds both in practice.
- **Fix direction:** Call the stored cancel in the `execDone` case (and
  before spawning a replacement); wait for `execDone` (bounded) before
  returning from the `sigCtx.Done()` case when `running`.
- **Confidence:** High on the dropped cancel; medium on embedder impact.

### P3-4 — Kernel execute loop busy-spins for the graceful window when cancellation races a socket drop

- **Where:** `internal/runtime/kernel.go:176-192` (idempotent
  `interrupt()`), `218-225` and `234-242` (lost-channel / failed-reconnect
  branches `continue` while `ctx.Err() != nil`).
- **Trigger:** Caller cancels (Ctrl-C via `run`'s NotifyContext) at the
  same moment the channels socket drops, or reconnect fails after cancel.
  `interrupt()` disables `ctxDone` and is a no-op thereafter, but the
  closed `lost` channel stays ready forever, so the select loop spins —
  allocating/stopping a timer per iteration — until the graceful idle
  deadline (`GracefulCancelTimeout`, default 2 s) expires and `kernel.go:202-205`
  force-closes. Buffered iopub/shell messages are still processed
  (pseudo-random select among ready cases), so results are not lost.
- **Impact:** ~2 s of 100 % CPU churn on an already-failing execution.
  Cosmetic but ugly, and it delays the force-close error path.
- **Fix direction:** After `interrupt()`, stop selecting on `lostChan`
  (nil it, like `ctxDone`), or break to the graceful wait on timer/iopub/
  shell only.
- **Confidence:** High (control-flow read).

### P3-5 — Self-update replacement has no inter-process lock; a concurrent startup can delete the rollback backup mid-swap

- **Where:** `internal/update/install.go:250-300` (`replaceBinary`:
  rename target→`.old`, rename tmp→target, rollback rename on failure —
  no lock), called from `cli/update.go:56` with no CLI-level lock;
  `internal/app/app.go:109-114` (`CleanupOld` deletes `target + ".old"`
  at every startup).
- **Trigger:** Two concurrent `golab update --install` processes, or a
  second golab starting while the first is between the two renames: the
  second startup's `CleanupOld` removes the `.old` backup the first
  process is relying on for rollback (`install.go:292-293`).
- **Impact:** In the worst interleaving the install fails with "rollback
  also failed" and manual recovery from a `.old` that no longer exists;
  the running old binary is replaced by the temp rename in the success
  path, so data loss needs the second rename to fail too. Rare.
- **Fix direction:** Take an exclusive flock on a lock file beside the
  executable for the whole `replaceBinary` (and symmetrically in
  `CleanupOld`), serialising updaters and startups against the swap.
- **Confidence:** Medium (interleaving read, not reproduced).

### P3-6 — `RuntimeFor` attach callbacks swallow session-persistence errors

- **Where:** `internal/app/app.go:368-377`: `OnKernelStarted` /
  `OnSessionStarted` do `_ = d.Store.Put(*s)` and discard the error.
- **Trigger:** `Store.Put` fails during attach (lock timeout after 10 s,
  corrupt file racing in, disk error). Attach still succeeds and the
  caller runs against a kernel whose id/session id was never persisted.
- **Impact:** The next CLI invocation inspects a stale/missing kernel id
  (404 → silently creates a replacement kernel, `runtime.go:113-142`),
  losing kernel-resident state (variables, mounted state) with no
  diagnostic. Self-healing, but invisible.
- **Fix direction:** Surface the failure (log at minimum via `d.Log`,
  or fail the attach) instead of discarding it.
- **Confidence:** High on the swallow; impact bounded by the fallback.

### P3-7 — "Streaming" contents reads still materialise the whole encoded payload in memory

- **Where:** `internal/contents/contents.go:808-809` (`dec.Decode(&rawContent)`
  retains the full content value), `:852-856` (directory entries decoded
  from the retained bytes), `:869-889` (`applyStringContent`: `s` copy of
  the full string, then `io.Copy` to `dst`). The recursive download
  comment claims the opposite: "Stream decoded content into a temp file …
  instead of retaining whole files in RAM" (`recursive.go:407-410`).
- **Trigger:** `golab files pull` / `DownloadDir` on a multi-hundred-MB
  remote file: peak memory is roughly the retained encoded JSON string
  plus a second full string copy (≈2.7× file size) before the temp file
  receives a byte, despite the streaming design intent.
- **Impact:** OOM risk on large downloads on small machines; no
  correctness loss (bytes are identical).
- **Fix direction:** Decode the `content` field as a streaming token
  (base64-decoding reader over the JSON string) without retaining
  `rawContent`, at least on the `dst != nil` path; correct the comment
  until then.
- **Confidence:** High on retention (code read); severity is
  machine-dependent.

---

## Checked and clean (auditable absences)

Verified by grep + surrounding-code reads in the sampled files; "clean"
means no counterexample found in the sampled scope, not a proof for the
whole tree.

- **No TLS verification disabled** (`InsecureSkipVerify` set to true) anywhere under `internal/` (grep: 0 hits).
- **No string-matching of HTTP status codes.** Grep for `"404"`/`"401"`/
  `StatusCode ==` finds only typed comparisons against `http.Status*`
  constants feeding typed errors (`colabapi.StatusError`,
  `runtime.SessionLostError`, `contents.StatusError`); the single
  error→exit-code table uses `errors.Is/As` throughout
  (`internal/cli/errors.go:69-128`). Caveat noted, not a finding:
  `flagError` (`errors.go:127`) does not redact its message; sampled
  cobra/pflag errors echo only values the user themselves typed, destined
  for their own stderr.
- **No `TODO`/`FIXME`/`XXX`/`HACK`** in non-test `internal/` code (grep: 0).
- **HTTP timeouts at every layer on production paths:** `colabapi`
  clones and tunes the oauth2 transport (dial/TLS/header/idle/client,
  `client.go:160-235`); `runtime` default client + per-request 30 s ctx
  (`rest.go:32-45,81`); `contents` tuned transport + per-request ctx
  (`contents.go:932-954`); `auth` `newBaseTransport` (`auth.go:351-366`);
  `update` explicit transport + redirect allowlist (`http.go:88-138`);
  `sshx` handshake client (`wire.go:61-77`). Caveat: caller-injected
  custom `RoundTripper`s bypass transport tuning in `colabapi`/`contents`
  clones (documented in code; production wiring uses nil/oauth2 clients).
- **XSSI strip + GET-then-POST XSRF:** `stripXSSI` (`client.go:299,309-311`);
  assign (`client.go:404-440`), unassign (`576-587`) and credentials
  propagation (`786-808`) all GET a token before POSTing; Public-API
  `requestId` is minted once per logical assign and reused across retries
  (`public.go:161-163`), with GET reconciliation before any re-POST
  (`public.go:190-218`, tunnel equivalent `client.go:483-556`).
- **State write atomicity (sessions/settings):** flock → read-under-lock →
  temp in same dir → `chmod 0600` → write → `Sync` → close → backup →
  `ReplaceAtomic` → parent-dir sync (`state.go:139-150,420-470`;
  `platform/atomicwrite.go:19-62`); corrupt JSON and newer schema abort
  with `ErrCorrupt`/`ErrNewerSchema` (`state.go:378-380`,
  `schema.go:66-68`). The zero-length exception is P2-2 above.
- **Token file tier:** symlink/FIFO/special-file refusal with post-read
  inode recheck and mode repair (`internal/auth/tokenstore.go:245-277`),
  flock + atomic 0600 save (`288-304`); corrupt stored OAuth blob falls
  back to fresh consent, never to a guessed endpoint (`oauth2.go:270-289`,
  canonical token/auth URIs pinned `oauth2.go:39-44,207-249`).
- **Updater verification before mutation:** checksum (constant-time,
  `verify.go:56-70`) and sigstore bundle (Fulcio chain, SCT, Rekor,
  observer timestamps, pinned issuer + `owner/repo … release.yml@refs/tags/v`
  identity regex with `QuoteMeta`, digest bound to artifact,
  `verify.go:131-195`); SBOM predicate gate (`sbom.go:36-52`);
  no-downgrade with invalid-current tolerated only for dev builds
  (`version.go:57-72`); extraction checks member *types* before names,
  exact flat allowlist, duplicate-binary rejection, decompressed-size
  bound (`install.go:110-223`); downloads bounded with truncated-body
  detection (`http.go:143-182`). No path traversal into the filesystem:
  only the single allowlisted member's bytes are ever read, nothing is
  extracted to disk under attacker-controlled names.
- **WS/kernel bounds:** frame decode validates buffer counts/offsets
  before slicing (`frame.go:62-112`, 64 MiB read limit set at dial,
  `ws.go:478`); accumulator caps 1024 outputs / 32 MiB, journal caps
  256/8 MiB with oldest-first eviction (`accumulator.go:8-14`,
  `journal.go:9-14`); reconnect is bounded (30 s budget, session-lost is
  terminal, `ws.go:388-445`); request-id stability: caller-supplied
  `MsgID` is used verbatim as the execute_request id and journal key
  (`kernel.go:91-99,149-155`), persisted before submission by
  `executeTracked` (`run.go:161-179`).
- **SSH session cancellation (non-proxy modes):** ctx watcher closes
  session+client (`session.go:102-111`); verified against module source
  (x/crypto v0.59.0, `ssh/session.go` `Wait`/`start`): `Wait` closes the
  stdin pipe writer, so `session.Run` returns even with the local-stdin
  feeder goroutine still blocked reading — that goroutine leaks only
  until process exit. The proxy bridge lacks this pipe trick (P1-1).
- **stdout purity (sampled):** repo-wide grep finds `fmt.Print`/`os.Stdout`
  only in wiring defaults (`app.go`, `sshx/config.go`, `main`); sampled
  diagnostics go to `d.Stderr` (`ssh.go`, `run.go`, `maxcu.go`,
  `automation.go` hook paths); sampled `[colab]`-prefixed stdout writes do
  not exist — stdout writes found (`tail`/`grep`/`du` chunks,
  `vm_commands.go:169-341`) are program payload, as required. Download/
  upload progress in `files.go`/`sync.go` sampled sites goes to stderr.
- **`res.Outputs` dereferences are error-guarded** at all sampled sites
  (`automation.go:141-145`, `env.go:113-158`, `execution.go:523-548`,
  `run.go:574-646`); the suspected REPL nil-result panic does not exist —
  `repl.Result` is a value type and the adapter returns a zero `Result`
  on error (`execution.go:682`, `repl/types.go:39-48`).
- **Defer-in-loop sampled and benign:** `sync.go:919` defers temp removal
  inside the apply loop — successful iterations rename the temp away
  (deferred remove is a no-op), failures return immediately, so at most a
  failed iteration's temp lingers on disk until the sync ends.
  `files.go` defers are function-scoped. No mutex-copy hazards:
  `go vet` (includes copylocks) is clean over all priority packages.
- **Goroutine/ticker hygiene (sampled):** every `NewTicker`/`NewTimer` in
  priority packages has a `Stop` on the exit path; `UploadDirJobs`
  workers are joined via `wg.Wait` with feeder-side ctx select
  (`recursive.go:305-351`); CU monitor `Stop` joins its goroutine
  (`maxcu.go:112-120`); update `MaybeCheck` wait-func joins the checker
  (`check.go:184-195`, joined in `root.go:274-276` before the writers go
  away); keyring single-flight publish/consume is happens-before safe via
  `sync.Once` + channel close (`secrets.go:69-84,160-183`).

## Sampling / coverage statement

79.6k LOC cannot be line-read by one reviewer; sampling was risk-ordered
as briefed. Honest per-package coverage (non-test code read in full or in
the stated part, plus package-wide greps for every pattern in "Commands
run"):

| Package | ~LOC (non-test) | Read | Notes |
|---|---|---|---|
| `internal/state` | 697 | 100 % | `state.go`, `schema.go` full |
| `internal/runtime` | 2,389 | ~92 % | all files full except `message.go` (struct glue, grep-only) |
| `internal/colabapi` | 1,716 | ~75 % | `client.go`, `public.go` full; `errors/env/types.go` grep-only |
| `internal/contents` | 1,528 | 100 % | `contents.go`, `recursive.go` full |
| `internal/sshx` | 2,094 | ~55 % | session/runner/proxy/wire/lifecycle/signals/resize full; `hostkey.go` partial (lock/read/write); `keys/config/command/terminal/agent_*` grep-only |
| `internal/repl` | 1,044 | ~90 % | `tty/piped/output/types` full; `highlight/sanitize` grep-only |
| `internal/cli` | 12,388 | ~25 % + greps | `errors/root/ssh/update/maxcu` full; `run/execution/automation/secrets/vm_commands/utility/sync/files/env` targeted sections; `os.Stdout`/`NotifyContext`/defer greps package-wide. **Lowest coverage — treat cli absences as sampled, not proven** |
| `internal/update` | 1,443 | ~95 % | all full except `trust.go` (grep-only) |
| `internal/auth` | 1,762 | ~94 % | `tokenstore/oauth2/adc/logout` full; `auth.go` constructors/transports section |
| `internal/app`, `internal/platform` | — | targeted | `app.go:260-379` + wiring greps; `atomicwrite.go` full |

Areas deliberately not deep-read (other workstreams own them): boundary/
import rules, OWASP detail, CI/release config, docs drift, and the
remaining ~75 % of `internal/cli` command bodies.

## Commands run

All read-only; no test suite executed (parallel-agent constraint), so no
pass/fail claim is made anywhere above. No code was modified; this report
is the only file written.

- `git rev-parse --short HEAD` → `3d9b024`; `wc -l` inventory of all
  priority packages (counts in the table above).
- Grep hunts (non-test `internal/` unless noted): `context.Background()/TODO()`
  (49 hits — each priority-package hit read in context), `TODO|FIXME|XXX|HACK`
  (0), `"404"|"401"|StatusCode ==` (4 hits, all typed-constant comparisons),
  TLS-verification-disabled (0), `defer …Close/Unlock/Remove/Stop` (33),
  `, _ :=` / `_ = …Close()` (129, security-relevant paths read),
  `http.Client{|http.Get|DefaultClient|&http.Transport` (19),
  `Timeout:|DialContext|TLSHandshakeTimeout|ResponseHeaderTimeout|IdleConnTimeout`
  (89), `go func()` (23), `NewTicker|NewTimer` (21),
  `sync.Mutex|Once|RWMutex` (49), `io.ReadAll(` (16),
  `fmt.Print|os.Stdout|log.Print` in `internal/cli`, `Fprint(d.Stdout…[colab]`
  (0 diagnostics-to-stdout found), `SetInterspersed` (run/ssh/trace only),
  `signal.Notify|NotifyContext` (cli: run+resume only), `.bak` readers (none
  in `state`), `SettingsStore.Load/Save` call sites (5 RMW sites),
  `createSession(` call sites (detach/env/run/ssh/waitcapacity).
- `go vet ./internal/state/... ./internal/runtime/... ./internal/colabapi/... ./internal/contents/... ./internal/sshx/... ./internal/repl/... ./internal/update/... ./internal/auth/... ./internal/cli/... ./internal/platform/...` → exit 0, no diagnostics.
- Read `golang.org/x/crypto@v0.59.0/ssh/session.go` (`Wait`, `start`,
  `stdin/stdout/stderr` copy funcs) from the local module cache to verify
  the session-cancellation claim in P1-1's checked-clean counterpart.
- Full reads listed in the sampling table (all priority files named
  there were read end-to-end unless marked partial/grep-only).

Library-semantics items (io.Copy blocking, x/crypto `Wait`, context child
accumulation) are labelled **inferred** in the findings where they rest on
documented Go/library behaviour rather than executed reproduction; no web
verification was needed beyond the local module source.
