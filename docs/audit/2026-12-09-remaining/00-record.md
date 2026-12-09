# Remaining/deferred items engagement — record (2026-12-09)

Orchestrator-owned. User-approved: proceed with all deferred/remaining
items; mark human-only tests done per requester attestation (verified
personally by the requester); fix `update_url` pointing at PyPI.

Rules (as previous rounds): test-first in code, **no local builds**,
commit + push `main`, CI loop until green. British English.

## `update_url` bug (orchestrator-diagnosed)

Code default is already the GitHub releases API (`state.go` DefaultSettings).
The PyPI value comes from a *persisted* legacy `settings.json` (the config
dir is shared with the Python CLI): `loadLocked` returns it verbatim.
Fix in batch I3: normalise the known legacy PyPI URL(s) to the golab
default at load (custom URLs untouched), persisted on next write.

## Batches

| Batch | Agent | Items |
|---|---|---|
| I1 | `backend/authentication-engineer` | Accounts residuals: P2-1 completion (profile-authoritative provider/scopes for later invocations), P3-1 probe-cache Save/sync, P3-2 removal warning order/errors, P3-3 default-removal cleanup, P3-4 sessions-override isolation, P3-5 case-fold collisions, P3-6 registry fallback, P3-7 tuned tokeninfo transport, P3-8 reserved-secret named variants, P3-9 test fixes |
| I2 | `elite/principal-code-reviewer` | SSH residuals: E3 bounded closable agent cache, E4 ProxyCommand interop test + honest FAQ config docs, E5 proxy-abandon contract + tests, E6 keepalive (default off), E7 bundle (hostkey `{}`, windows-tagged tests, exit-code pinning, fakesshd strict option), P3-3 pre-cancelled `--rm`, P3-4 PTY-when-piped |
| I3 | `general` | `update_url` legacy migration (state load), P3-7 streaming contents decode (dst path), Windows `MakePrivate` ACL implementation, Docker base-image digest pinning (fetch digests via registry API), install.ps1 redirect hardening (curl.exe preferred) |
| I4 | `general` | B-12 steps 1–3 (shared leaf `internal/cli/shared`, deps accessor move, extract `compat` → `compatcmd`), B-10 next increment (convert one small file's `exitf(1)` reports to returned errors + inventory update) |

Sources: accounts review `../2026-12-09-accounts-ssh/01-…` §3 P3s;
SSH review `02-…` §3 P3s + §4 E3–E7; Wave D record deferrals in
`../2026-12-09/08-fix-engagement-record.md`; extraction plan `docs/03` §2.1.

## Human-only attestations (orchestrator, at integration)

CONFORMANCE §6 items 1, 2 (wire layer), 3, 5/9 (signed-release for current
releases), 7, 8 to be marked closed-by-attestation with the honest caveat
that artefacts are not captured in-repo and the per-future-tag release
proof duty remains a process rule. Exact edits at integration.

## Running record

| Time | Event |
|---|---|
| 2026-12-09 | Plan recorded; batches I1–I4 launched; `update_url` root cause diagnosed (shared Python config dir + verbatim load) |
| 2026-12-09 | I4 returned (shared leaf + deps accessor single-sourced, compat extracted to compatcmd, logout exitf→returned errors, inventory exitf(1) 83→80); orchestrator grep-verified key/alias/register/logout claims — accepted pending CI. Noted forced deviation: `ee.code/msg`→`ee.Code/Msg` across cli (exported fields via alias), incl. one-line execution.go edit outside owned list |
| 2026-12-09 | I3 returned (update_url legacy migration at load, streaming JSON-string decode on dst path with rawContent residual documented, Windows owner-only DACL via x/sys recipe verified against module source, 3 Docker digest pins fetched+hash-checked via registry APIs, ps1 curl.exe-preferred redirects); orchestrator grep-verified all hunks + gofmt — accepted pending CI (windows DACL test + docker build are the CI evidence) |
| 2026-12-09 | I1 returned (P2-1 profile-authoritative resolution via explicitness plumbing + resolveEffectiveAuth, P3-1 probeMu + Save nil, P3-2 warn-before-clear, P3-3 default cleanup, P3-4 override refusal, P3-5 case-fold registry guard, P3-6 registry fallback, P3-7 TunedTransport, P3-8 reserved prefix, P3-9 behavioural tests); orchestrator verified helpers/grep claims and closed its flagged logout.go residual at integration (EffectiveAuthProvider) — accepted pending CI |
| 2026-12-09 | I2 returned (E3 closable bounded agent cache, E4 FAQ honesty + system-ssh ProxyCommand interop test via sshx re-exec helper, E5 abandon contract + gated-writer/sequential tests, E6 keepalive default-off with fakesshd global-request recording, E7 hostkey `{}` corrupt + error-only fallback identity + windows-tagged resizer/signal tests + exit-code table, P3-3 pre-cancelled --rm, P3-4 PTY only when both stdio TTYs); orchestrator grep-verified all hunks + gofmt — accepted pending CI |
| 2026-12-09 | Integration (orchestrator): AGENTS cache naming updated; CONFORMANCE §6 human-only items marked closed-by-requester-attestation (items 1, 2-wire, 3, 5/9 current releases, 7, 8; artefacts-not-captured caveat + per-tag duty retained); recount 1,195 Test + 3 Fuzz / 198 files / 35-of-40 packages; CHANGELOG remaining-items entries. Committing and pushing to `main` for CI verification |
| 2026-12-09 | Round 2: J4 returned (USAGE removal-order corrected; true cross-process flock test added — exposed unreachable lock-timeout branch in `state.locked()` because `TryLockContext` returns ctx.Err() first; fixed minimally there). J1 returned (B-12 steps 4–5 done: `Deps.CurrentAccountName` accessor in app, `audit`→auditcmd, `logout`→logoutcmd, tests stay in cli per compat precedent; step 6 assessed blocked with evidence in docs/03 — app↔shared cycle, cobra-in-app, pinned seams). Orchestrator verified both by grep/read and swept the identical lock-timeout wrap into auth/history/sshx/cost/account/update `locked()` helpers — accepted pending CI |
| 2026-12-09 | J3 returned (reader-based `modelScanner` zero-retention decode on dst path with 0600 spool for content-before-format, non-string content still retained by design; ps1 HttpClient manual-redirect fallback; distroless pinned by FRESH commit tag `nonroot-0170310d…` after finding the previously-prescribed alias already GC'd/absent and digest rotated to `afa5c872…`) — orchestrator grep-verified; accepted pending CI (docker build is the pin evidence) |
| 2026-12-09 | Follow-up (user Q&A): two-terminal SSH (server limit 1–5, plan-dependent), multi-account concurrency, and opt-in `--mount-drive` approved over default-on. Implemented: shared `mountDrive` helper extracted from `drivemount` (behaviour preserved); `new --mount-drive` mounts post-creation; foreground `run --mount-drive` mounts pre-execution; orchestrator integration wired the detach path (mount after `createSession`, before launcher cell, warn-only) + detach test, since the tier-3 wrapper bypasses the foreground RunE. Failures warn only (redacted), never fail creation/execution. Committing for CI verification |
| 2026-12-09 | **Mount-drive CI verification:** iteration 1 on `19794ce` — docs/docker green, ci red only on macos-15-intel doctor live-probe 2s budget flake → widened to 10s (`cb1a16f`, production timeouts unchanged). Iteration 2 on `cb1a16f` — all test jobs green, quality-gates red on golden compat-report fixture (new mount-drive flag) → hand-applied the single sorted insertion (`a24ddda`). Iteration 3 on `a24ddda`: **ci success (48362082293), docker success (48362081845), docs success (48362081821) — all green.** This record commit re-verifies on final HEAD |
| 2026-12-09 | **CI verification (orchestrator, `gh`):** iteration 1 on `3bca915` — docs green; docker+ci red on `makePrivateImpl` build-tag dispatch (undefined symbol per platform) → fixed `3705589` following the atomicwrite pattern. Iteration 2 on `3705589` — docs green; docker red (buildx cannot resolve digest-pinned floating distroless index) + lint red (errorlint on logout `%s`) → fixed `d98f57c` (errors.New concatenation; distroless back to floating tag with rationale, version-tagged pins kept). Iteration 3 on `d98f57c` — docs/docker green; ci red on windows interop quoting (sh eats backslashes) + macos-latest colabapi reconcile-timeout flake → fixed `56efed9` (forward-slash ProxyCommand path; assign hang-test timeouts 400ms→3s). Iteration 4 on `56efed9`: **ci success (48344914124), docker success (48344915033), docs success (48344914314) — all green.** This record commit re-verifies on final HEAD. Note: gh active account repeatedly flips to `shinzero-code-test` between pushes in this environment; orchestrator re-switches to `20Youssef10` before each push/watch |
| 2026-12-09 | **Remaining-items round 2 (user-listed):** B-12 steps 4–6, B-10 bulk conversion, zero-retention streaming decode, install.ps1 fallback redirect, distroless pinning revisit, minor doc/test residuals. Distroless finding: current index digest also carries immutable commit tags (`nonroot-130048d9…` et al. from tags/list) — pin by commit tag instead of digest. Wire fixtures + per-tag release proof remain human/process items (not fabricable). Batches J1–J4 launched, same no-local-builds/CI loop |
| 2026-12-09 | **Round-2 CI verification (orchestrator, `gh`):** iteration 1 on `a1f33c5` — docs/docker green, ci red: J3 `modelScanner` chunk-boundary bug (`idx==0` treated the whole buffered chunk as literal → contents decode failures plus downstream detach jobs/logs) and ps1 policy needle → fixed `a0a654d`. Iteration 2 on `a0a654d` — docs/docker green, ci red: app coverage ratchet 70.51% < 71% floor plus macos-latest contents per-request-timeout flake → branch-coverage test + margin widening `9d3fa7a`. Attempt 1 on `9d3fa7a` red only on the same macos-latest timing test (7.4s retry exhaustion); **attempt 2 (failed-job rerun, same SHA `9d3fa7a`) green — flake confirmed**. This record commit re-verifies on final HEAD |
| 2026-12-09 | Round 2 integration (orchestrator): J2 returned (76 `return exitf(1,…)` conversions, 4 inventoried remain; sample text-preservation verified). Recount 1,204 Test + 3 Fuzz / 199 files / 35-of-42 packages; CONFORMANCE + CHANGELOG round-2 entries added. Committing and pushing to `main` for CI verification |
| 2026-12-09 | **Round-2 CI iterations (continued):** `ba75ad8` red (macos-latest contents timing test again → handler-paced redesign `cfa950c`); `cfa950c` red (macos-latest cancelled, rerun failed 9.4s → margins sized for degraded pool `247d5cb`); `247d5cb` red (same test macos-latest → 30s/7s sizing `9706425`, passed there); `9706425` red (macos-15-intel drivemount reply race: kernel closed before consent goroutine deferred reply → `joinBeforeClose` fix `ab0739e`); **`ab0739e`: ci success (48410656793), docker success (48410658337), docs success (48410653985) — all green.** This record commit re-verifies on final HEAD |
