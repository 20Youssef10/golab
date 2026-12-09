# Audit synthesis and backlog — 2026-12-09 (orchestrator)

> Scope: whole-repo audit at HEAD `3d9b024` (`main`), six parallel read-only
> workstreams (`01`–`06`), orchestrator verification of every headline claim
> in source. No application code was changed; the tree gained only this
> directory. British English. Severity scales differ per report (WS2's P1s are
> architectural, WS3's P1 is user-facing); §3 re-bases everything onto one
> scale and says so where it matters.

## 1. Overall verdict

**No P0 / Critical finding in any workstream. The codebase is in good shape;
the documentation and gate plumbing around it are not keeping up.**

- Security (WS4): **Conditional GO** — no Critical/High. `Secret` redaction,
  OAuth pinning, atomic 0600 state writes, injection barriers, sigstore
  update gate and SSH TOFU all verified solid; `check-redaction.sh` and
  `check-paths.sh` pass; two Mediums (below).
- Code review (WS3): **Request changes / conditional no-ship** — no P0, but
  one P1 (ssh proxy hang on signal, mechanism-verified, not yet reproduced)
  and three P2s that should be fixed or explicitly accepted before release.
- Architecture (WS2): load-bearing boundaries **hold** (cli-import rule,
  protocol-package purity, credential planes, updater identity pin). Its P1s
  are maintainability risks, not release blockers.
- Release chain (WS6): live v0.6.0 verified clean end-to-end; the v0.1.6–8
  failure classes are closed by producer fix + automated guard.
- Quality (WS5): test reality (1,101 tests + 3 fuzz targets, 187 files,
  34/37 packages tested) is *stronger* than every doc claims. No
  fake-as-live-proof overclaims found anywhere.

The recurring pattern across WS1/WS2/WS5/WS6: **docs understate the code**
(stale counts, phantom gates, dead config described as live). Nothing found
was self-serving inflation — drift is uniformly in the honest direction,
which is precisely why it survived: nobody is motivated to fix docs that
make the project look smaller than it is.

## 2. Scoreboard

| WS | Report | Verdict | Worst item |
|---|---|---|---|
| 1 Map | `01-codebase-map.md` | No P0/P1 in scope | P2 doc drift bundle (see §4B) |
| 2 Architecture | `02-architecture-audit.md` | Boundaries hold | P1-1 composition bypass; P1-4 `cli` god-package (26,396 LOC) |
| 3 Code review | `03-code-review.md` | Conditional no-ship | P1-1 ssh proxy hang past SIGINT/SIGTERM (inferred, needs repro test) |
| 4 Security | `04-security-audit.md` | Conditional GO | F-01 MCP token in argv; F-02 budget guard fails open silently |
| 5 Quality | `05-quality-test-audit.md` | Honest but stale | Phantom nightly fuzz gate; `update` goleak `VerifyNone`; golden-doc drift |
| 6 CI/release | `06-ci-release-docs-audit.md` | Release chain clean | F-03 `docs.yml` over-privileged build job; RELEASING runbook wrong |

## 3. Consolidated backlog (de-duplicated, one severity scale)

### P1 — fix or explicitly accept before next release

| ID | Finding | Evidence | Origin |
|---|---|---|---|
| B-01 | SSH proxy bridge hangs past SIGINT/SIGTERM/SIGHUP when stdin is blocked: conn close cannot unblock `io.Copy` from unowned stdin, `wg.Wait()` never returns, repeat signals swallowed → SIGKILL required. **Mechanism-verified, unreproduced** — first step is a blocked-stdin cancel test | `internal/sshx/proxy.go:44-54` | WS3 P1-1 |
| B-02 | Zero-length `sessions.json`/settings/known-hosts read as empty store (contradicts the `ErrCorrupt` "never empty" contract); next write's `refreshBackup` overwrites the good `.bak` with the empty file — recovery destruction; host-key store silently TOFU-resets | `internal/state/state.go:372-374` vs `:25`; write `:457` | WS3 P2-2 |
| B-03 | No signal-derived context outside `run`/`resume` in `cli`: Ctrl-C during `new` / ssh-auto-create / detach allocation can orphan a billable VM with no local record (`repl`/`mcpserver` do have signal contexts; allocation paths don't) | grep `signal.NotifyContext` (cli: only run.go:416, resume.go:55) | WS3 P2-1 |

### P2 — spend-safety and trust (fix soon after P1 wave)

| ID | Finding | Evidence | Origin |
|---|---|---|---|
| B-04 | Chunked upload success trusted when server omits `size` (silent truncation possible); mitigations landed (typed error, size GET) but live >75 MiB SHA-256 proof still human-required | `internal/contents/contents.go:518-542` | WS3 P2-3, WS6 P0-3 |
| B-05 | Budget guard silently no-ops on missing file/profile — an explicitly requested enforced profile can be absent with zero warning before billable allocation | `internal/cli/budget.go:124-126` | WS4 F-02 |
| B-06 | `bundle verify --env` allocates a fresh VM without `guardBudget` | `internal/cli/env.go:263` (`createSession`; no `guardBudget` in file) | WS4 F-05 |
| B-07 | SSH identity key resolved only after auto-create allocation (bad key ⇒ wasted billable VM) | `ssh.go:242` → `sshx/runner.go:38` | WS4 F-03 |
| B-08 | MCP `--auth-token` flag places bearer token in argv (`ps` disclosure), breaching the project's own no-argv-secrets invariant; env var exists (`GOLAB_MCP_AUTH_TOKEN`) | `internal/cli/mcp.go:65`, `internal/mcpserver/serve_flags.go:202` | WS4 F-01 |

### P2 — architecture (maintainability, not release-blocking)

| ID | Finding | Evidence | Origin |
|---|---|---|---|
| B-09 | Composition-root bypass: `auth.New` (`cli/account.go:84,140`) and `state.NewStore` (`account.go:319`, `session.go:465`, `auditsec:234`) constructed outside `app.New`; duplicated per-account wiring | WS2 P1-1 |
| B-10 | Error table not single: `mapError` has 5 call sites; dozens of direct `exitf` bypasses (incl. hand-rolled 404/401 mapping `helpers.go:303`) | `internal/cli/errors.go:69` | WS2 P1-2 |
| B-11 | Package-level mutable state beyond documented exceptions: keyring probe cache (`cli/secrets.go:102`), ssh agent-signers cache + second `sync.Once` (`sshx/keys.go:390`), `logx` singleton, unbounded `nbPathLocks` (`mcpserver/nbtools.go:30`). AGENTS.md "one sync.Once" is false as built | WS2 P1-3, WS1 A8 |
| B-12 | `internal/cli` god-package: 26,396 LOC, 31 internal deps; commands import `app`+`state`+protocol directly. Incremental extraction only — no big-bang | WS2 P1-4 |
| B-13 | Exported mutable policy vars (`auth.Scopes`, `agentinstall.AllAgents`, …) any importer can mutate; `history→state` coupling; promotability claim overstated (protocol pkgs import `logx`/`platform`); `runtime` hook worker derives ctx from `Background` not caller | WS2 P2-1…P2-4 |

### P2 — gates and CI plumbing honesty

| ID | Finding | Evidence | Origin |
|---|---|---|---|
| B-14 | "Nightly long fuzz gate" does not exist (comments only, `Makefile:61`, `ci.yml:117`); `repl.FuzzSanitize` silently excluded from `make fuzz`/CI (only 2 of 3 targets run) | WS5 F1, WS6 F-07 (independent agreement) |
| B-15 | `update` goleak is single-test `VerifyNone` — per upstream goleak semantics it checks only its own empty test, contradicting its comment; other 6 packages correctly use `VerifyTestMain` | `internal/update/testmain_test.go:13-18` | WS5 G1 |
| B-16 | `docs.yml` build job inherits workflow-level `id-token: write` + `pages: write` while pip-installing requirements — scope to deploy job | `.github/workflows/docs.yml:12-15,28` | WS6 F-03 |
| B-17 | No `timeout-minutes` on ci/docker/docs/release/qemu jobs (360-min hung-job exposure); no PR concurrency-cancel in ci | `grep -c timeout-minutes` = 0 in 5 workflows | WS6 F-05 |
| B-18 | Disabled-by-default incoherence: qemu dispatch bypasses kill-switch var; termux-nightly can never go green (guard + TODO steps always fail) | WS6 F-06 |

### P2 — one docs truth pass (found independently by WS1, WS2, WS5, WS6)

| ID | Drift | Correct value |
|---|---|---|
| B-19a | CONFORMANCE counts 664 tests / 103 files / 23 pkgs (25 total) | 1,101 Test + 3 Fuzz (+7 TestMain), 187 files, 34 tested of 37 pkgs |
| B-19b | AGENTS.md + CONFORMANCE §6.2: `testdata/golden/` "only READMEs, zero fixtures" | 8 scenarios / 32 files since v0.5.0 (wire/ genuinely empty) |
| B-19c | `DELTAS.yaml` referenced by AGENTS.md, absent, never read by `golden.sh` | Decide: create it or strike the references |
| B-19d | AGENTS.md `internal/platform/netfix` path | Does not exist; shim is in `platform.go:147-189` |
| B-19e | AGENTS.md goleak package list; interspersed-flag note (`run`/`ssh`) | 7 pkgs (auth/cli/mcpserver/repl/runtime/sshx/update); `trace` also disables interspersed (`trace.go:73`) |
| B-19f | MIGRATION/FAQ/USAGE: separate 42-tool `golab-mcp` binary in v0.5.0 archives; `golab 0.5.0` examples; USAGE enumerates 43/46 tools | Embedded `golab mcp` (46 tools), shim deprecated, code 0.6.0 |
| B-19g | docs-site `commands.yml`/`nav.yml`: 55 commands | 57 visible (missing `mcp`, `init-gcp-project`) |
| B-19h | RELEASING.md runbook "goreleaser publishes"; `.goreleaser.yaml` `release:` block | Actual: `--skip=publish` + sign-job `gh release create` (`release.yml:87,218`); block is dead config |
| B-19i | Coverage §3 wording double-counts state/sshx; ratchets are honest 2–3pt-below-measured non-regression gates | 3 pkgs on global floor (colabapi/runtime/auth), 12 ratcheted |
| B-19j | Tracked `scripts/__pycache__/update-packaging.cpython-312.pyc`; no `__pycache__` gitignore rule | Remove from git + ignore |

### P3 / Low / Info (backlog, details in source reports)

- WS3 P3-1…P3-7: settings RMW lost-update; cleared token resurrected in-process by probe-cache bytes (companion to B-11); REPL dropped cancel + unjoined exec goroutine; kernel execute busy-spin on cancel+drop; unlocked self-update swap vs `CleanupOld`; swallowed `Store.Put` errors in `RuntimeFor` callbacks; whole-payload retention in "streaming" contents reads.
- WS4 Lows/Info: MCP loopback no cross-origin protection + plaintext HTTP on LAN binds (`mcpserver.go:285-290,395`); Windows `MakePrivate` no-op (`platform.go:137-142`, known since AUDIT-02 S-12); install.sh tar link members, install.ps1 unbounded tar allocation/redirect downgrade; secret prelude rides in `store_history=true` cells + detached `payload.b64` persists on VM; history export doesn't re-redact legacy payloads; plain-string credential copies outside `Secret`; library-level host override in `colabapi.New`; two one-shot GETs bypass tuned transport.
- WS6 Lows/Info: packaging bump instructions still say "0.5.0"; live-e2e secret at job scope + failed `exec` skips `stop` (sweeper catches, loud); Docker base images tag- not digest-pinned; skills archive predictable `/tmp` path; install.sh platform gaps (fail-closed); skills drift guard hardcodes 6-file list (`agentinstall_test.go:551-558`).
- WS1 Info: `use`/`account use` and `log`/`logs` name collisions; `vmstat.ExtractJSON` exported without external caller; `fakekernel` has no own tests (covered indirectly via 16 consumers); duplicated skill/snapshot embeds (guarded pair verified byte-identical by WS6).

## 4. Prior-audit status (WS6 §7, spot-verified by orchestrator)

Old `AUDIT-INDEX.md` P0 backlog at HEAD `3d9b024`: **P0-1, P0-2, P0-4, P0-5,
P0-7, P0-8 CLOSED**; **P0-6 CLOSED** with the evergreen per-tag
`update --install` proof duty (unrecorded for v0.6.0); **P0-3 PARTLY
CLOSED** — code mitigations landed, live >75 MiB proof still human-required
(B-04). The November audit corpus is otherwise superseded by this round;
recommend marking `AUDIT-INDEX.md` as historical-superseded rather than
maintaining it in place.

## 5. Cross-checks, reconciliations, and confidence

- **Corroborations:** phantom nightly fuzz (WS5+WS6), golden/`DELTAS.yaml`
  drift (WS1+WS5), MCP counts (WS1+WS6), stale CONFORMANCE counts
  (WS1+WS2+WS5+WS6 — orchestrator recomputed independently).
- **Reconciled apparent conflict:** WS4 "atomic state writes verified solid"
  vs WS3 P2-2 — both true: writes are atomic (temp+fsync+rename); *reads*
  treat a zero-length file as an empty store and the next write then
  refreshes `.bak` from that empty file. Atomicity does not cover
  externally-truncated files.
- **Confidence caveats carried:** B-01 is mechanism-verified but
  unreproduced (labelled inferred by WS3); WS3 sampled `cli` at ~25% + greps
  (state/contents 100%, runtime/auth/update ~90%) — a full `cli` line review
  remains undone; WS6 did not run `goreleaser check` (binary absent) and
  compensated with live-release inspection; WS5 ran only `internal/version`
  tests this round (no full suite, per parallel-agent constraint).
- **Orchestrator verification:** every headline above was spot-checked in
  source by the orchestrator (file:line re-read or grep), not taken on
  assertion — details in `00-execution-plan-and-record.md` §5.

## 6. Human-only items (unchanged, still blocking any "done" claim)

Live OAuth re-consent; Drive mount consent; interactive TTY `repl`/`ssh`;
>75 MiB chunked-upload SHA-256 proof (B-04); GET-only wire captures for
`testdata/wire/` (human-captured from the official Python CLI, never
fabricated); per-OS device matrix (Termux/Windows/macOS/QEMU); live GCP
quota-project proof; next signed-tag install proof. Full list: WS4 §7,
CONFORMANCE §6.

## 7. Recommended sequencing (next engagements, each test-first per AGENTS.md)

- **Wave A — small correctness/spend fixes:** repro test + fix B-01; B-02
  (zero-length ⇒ `ErrCorrupt`; never refresh `.bak` from an unreadable/empty
  file); signal contexts for allocation paths (B-03); budget fail-open
  warning (B-05); `guardBudget` in `bundle verify --env` (B-06); key-before-
  allocate for ssh (B-07); MCP token env-only (B-08, needs decision D2);
  `docs.yml` permission scoping (B-16); `timeout-minutes` (B-17).
- **Wave B — one docs truth pass:** B-19a…j in a single commit touching
  CONFORMANCE, AGENTS.md, MIGRATION, FAQ, USAGE, RELEASING, docs-site data;
  extend the tool-count guard test to README/FAQ/MIGRATION; decide
  `DELTAS.yaml` (D3); untrack `__pycache__`.
- **Wave C — gates honesty:** real nightly long-fuzz workflow or delete the
  claim (D4); add `repl.FuzzSanitize` to `make fuzz`; `update` goleak →
  `VerifyTestMain`; skills guard walks both trees.
- **Wave D — architecture increments (slow burn):** `app.Deps` factories for
  account/auth construction (B-09); error-table inventory → single mapping
  (B-10); decide-or-document package-lifetime caches (B-11); copy-returning
  policy accessors (B-13). No big-bang `cli` split (B-12).

## 8. Decisions needed from the user (recommendations given; nothing blocked the audit)

- **D1 — Approve a fix engagement?** Recommendation: yes, Waves A+B next
  (small, test-first, no live probes), C after, D as background increments.
- **D2 — MCP `--auth-token` (B-08):** remove the flag (breaking, env-only —
  recommended) or keep flag + deprecation warning?
- **D3 — `DELTAS.yaml` (B-19c):** create the file and wire `golden.sh` to
  read it, or strike all references? Recommendation: strike references
  unless golden divergences are actually being recorded.
- **D4 — Nightly fuzz (B-14):** add a scheduled long-fuzz workflow (cost:
  CI minutes) or correct the comments to match the 10s smoke? Recommendation:
  correct comments now; add nightly only if fuzz findings start appearing.

*End of synthesis. Source reports: `01` codebase map · `02` architecture ·
`03` code review · `04` security · `05` quality · `06` CI/release/docs.
Running record: `00-execution-plan-and-record.md`.*
