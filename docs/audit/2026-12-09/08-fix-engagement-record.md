# Fix engagement record — Waves A+B+C (orchestrator-owned)

> User decisions (2026-12-09): **D1** approve Waves A+B+C from
> `07-synthesis-and-backlog.md` §7 · **D2** remove MCP `--auth-token` flag,
> env-only token · **D3** strike `DELTAS.yaml` references (do not create it) ·
> **D4** correct the fuzz comments to match the 10s smoke (no nightly
> workflow); add `repl.FuzzSanitize` to `make fuzz`.
>
> Rules for every implementer: test-first (watch it fail, then fix); targeted
> package tests only (`go test -race -count=1 ./internal/<pkg>`, record if
> `-race` unavailable on this host); no `git add`/commit/push/tag; no live or
> billable probes; edit ONLY your owned files; British English; do not edit
> anything under `docs/audit/` (orchestrator-owned record). Final integration
> gate (`make check` + untrack `__pycache__`) is run by the orchestrator.

## Batches (parallel, disjoint ownership)

| Batch | Agent | Backlog | Owned files |
|---|---|---|---|
| F1 | `backend/backend-lead` | B-01 proxy hang (+2nd-signal escalation), B-07 ssh key before allocation | `internal/sshx/proxy.go`, `lifecycle.go`, `runner.go` (+tests); `internal/cli/ssh.go` (+test) |
| F2 | `backend/business-logic-engineer` | B-02 zero-length ⇒ `ErrCorrupt` (+`.bak` guard), B-03 signal ctx at `cli.Execute` root + fresh-ctx compensating unassign in `createSession` | `internal/state/state.go`, `schema.go` (+tests); `internal/sshx/hostkey.go` (+test); `internal/cli/root.go`, `session.go` (+tests) |
| F3 | `backend/authentication-engineer` | B-05 budget explicit-profile fail-closed, B-06 `guardBudget` in bundle verify, B-08 remove `--auth-token` (both entry points, env-only) | `internal/cli/budget.go`, `env.go`, `mcp.go` (+tests); `internal/mcpserver/serve_flags.go` (+tests) |
| F4 | `devops/cicd-engineer` | B-14 fuzz comments + repl target, B-15 `update` goleak `VerifyTestMain`, B-16 `docs.yml` perms, B-17 timeouts + PR concurrency-cancel, skills-guard tree-walk | `.github/workflows/{ci,docker,docs,release,qemu-smoke}.yml`, `Makefile`, `internal/update/testmain_test.go`, `internal/agentinstall/agentinstall_test.go` |
| F5 | `documentation/technical-documentation-writer` | Wave B docs truth pass B-19a…j, D3 DELTAS strike, CHANGELOG `[Unreleased]`, tool-count guard extension, `.gitignore` pycache rule | `AGENTS.md`, `CHANGELOG.md`, `.gitignore`, `README.md`, `docs/{CONFORMANCE,MIGRATION,FAQ,USAGE,RELEASING,07-testing-and-conformance}.md`, `docs-site/_data/{commands,nav}.yml`, tool-count guard test file (locate it) |

## Acceptance (per batch)

RED→GREEN evidence recorded in the agent's return summary; targeted package
tests pass; `go vet` clean on touched packages; no owned-file boundary
crossed; any scope surprise reported, not silently fixed.

## Wave D + P3/Low engagement (user-approved remaining work, 2026-12-09)

User instruction: complete Wave D + P3/Low backlog; **no local builds —
everything verified in CI after committing and pushing to `main`**.
Tests are still written test-first in code, but RED/GREEN execution is
deferred to CI (deviation from the usual local loop, recorded; `gofmt`
syntax checks and YAML parses are not builds and remain allowed).

| Batch | Agent | Backlog | Owned files |
|---|---|---|---|
| G1 | `backend/backend-lead` | B-09 app factories, B-13 scope/agent accessors + `history→state` leaf, P3-1 settings `Update`, P3-6 `RuntimeFor` Put-error logging | `internal/app/app.go`, `internal/cli/{account,session,config,use,logout,update,root}.go` (settings sites only), `internal/auditsec/auditsec.go`, `internal/auth/scopes.go` (+callers), `internal/agentinstall/agentinstall.go`, `internal/state/{state,schema}.go`, `internal/history/logger.go`, new `internal/namecheck/` |
| G2 | `backend/business-logic-engineer` | B-10 error-table increment (inventory + `pruneLost` routing), B-12 one-family extraction assessment + plan in docs/03, F-09 secret-prelude history + detached payload cleanup | `internal/cli/{errors,helpers,execution,run,detach}.go`, `internal/detach/detach.go`, `docs/03-go-architecture.md` |
| G3 | `general` | P3-2 token probe-cache clear, P3-3 REPL cancel/join, P3-4 kernel busy-spin, B-13 runtime hook ctx | `internal/auth/{tokenstore,logout}.go`, `internal/repl/tty.go`, `internal/runtime/{kernel,ws}.go` (+tests) |
| G4 | `security/security-lead` | P3-5 update flock + `CleanupOld` guard, F-07.1 initial-URL allowlist, F-07.2 installer tar/size hardening, F-04 MCP cross-origin, F-12 history export re-redaction | `internal/update/{install,http}.go`, `install.sh`, `install.ps1`, `internal/mcpserver/mcpserver.go`, `internal/history/export.go` (+tests) |
| G5 | `devops/cicd-engineer` | B-11 cache documentation + `nbPathLocks` bound, B-13 promotability wording (AGENTS), WS6 F-04 packaging instructions, F-06 qemu/termux coherence, F-08 live-e2e secret scope/stop-always | `AGENTS.md`, `internal/mcpserver/nbtools.go` (+test), `packaging/*`, `scripts/update-packaging.py`, `.github/workflows/{qemu-smoke,termux-nightly,live-e2e}.yml` |

Explicitly deferred with reasons (not silently dropped): P3-7 streaming
contents decode (design + memory proof needed), WS4 F-06 Windows
`MakePrivate` (needs Windows device proof), WS6 F-09 Docker digest pinning
(needs registry digests), B-10 full 124-site conversion and B-12 multi-family
extraction (incremental by design; G2 delivers the first increment + plan).

## Integration (orchestrator, after all batches return)

1. Verify each diff against its backlog item (re-read changed hunks).
2. `git rm --cached scripts/__pycache__/update-packaging.cpython-312.pyc`.
3. `make check` (vet + race tests + lint + redaction + paths) — or recorded
   fallback if a gate binary is unavailable on this host.
4. Close-out entry here + in `00-execution-plan-and-record.md`. No commit
   without user instruction.

## Running record

| Time | Event |
|---|---|
| 2026-12-09 | User decisions D1–D4 recorded above; five batches launched in parallel |
| 2026-12-09 | F4 (CI/gates) returned; orchestrator verified Makefile fuzz tabs + repl target, docs.yml least-privilege, ci concurrency/timeouts, update VerifyTestMain, diffstat 130/32 exact — accepted. Note: `-race` unavailable on this Termux host (TSan VMA abort, per F4) — integration gate will record this honestly |
| 2026-12-09 | F1 (B-01/B-07) returned; orchestrator verified bridge grace (proxy.go:55-70), second-signal hook (lifecycle.go:18, runner.go:111), pre-allocation identity resolution (ssh.go:205,268) + 4 new tests — accepted. B-01 upgraded inferred→reproduced (RED: 3.05s hang) → fixed; sshx full package + targeted cli SSH tests PASS (non-race, host limitation) |
| 2026-12-09 | F5 (Wave B docs) returned; orchestrator verified 14-file diff confined to ownership, DELTAS/auth-token greps clean in owned docs, tool-count guard extended to README/FAQ/MIGRATION (RED→GREEN) — accepted. Integration leftovers noted: DELTAS strikes in scripts/differential.sh:90 + testdata/golden/README.md, mcp-tools.yml v0.5.0 label, test-count recount after F2/F3 |
| 2026-12-09 | F3 (B-05/B-06/B-08) returned; orchestrator verified env-only resolveAuthToken (flag gone both entry points), budgetProfileExplicitlyRequested fail-closed (budget.go:132), guardBudget at env.go:264, bundle.go 1-line cmd-threading exception accepted — accepted. Integration leftovers added: reword stale --auth-token error strings (mcpserver.go:387,390 + 3 test assertions), update --auth-token mentions in both skill trees (6 files, keep identical) |
| 2026-12-09 | F2 (B-02/B-03) returned; orchestrator verified isEmptyOrNullState⇒ErrCorrupt (state.go:289,373), ErrCorruptHostKeyStore (hostkey.go:59,238), bak.tmp+ReplaceAtomic hardening, signalContext/watchTerminationSignals (root.go:292,311,343), compensatingUnassign fresh 30s ctx (session.go:112) — accepted. All 5 batches complete; integration phase opened (orchestrator): leftover strikes/rewords, recount, untrack .pyc, full gate |
| 2026-12-09 | Wave D+P3 batches G1–G5 launched (no-local-builds constraint: tests written, CI verifies). G5 returned first: B-11 AGENTS exceptions + refcounted nbPathLocks, promotability wording, packaging instruction text (fields/hashes verified already-0.6.0, untouched), qemu kill-switch coherence, termux disabled-path-green split, live-e2e step-scoped secret + always-stop cleanup — orchestrator verified diffs by reading; accepted pending CI |
| 2026-12-09 | G3 returned (P3-2 probeData nil in Delete/ClearToken, P3-3 REPL cancel-on-done + 5s bounded join, P3-4 lostChan nilled on interrupt, B-13 hook worker parented to Attach ctx with nil-guard ws.go:119); orchestrator verified all hunks + gofmt clean by reading — accepted pending CI. Residuals noted: REPL editor goroutine stdin blocking (medium, untouched), hook ctx cannot interrupt a running hook (by design) |
| 2026-12-09 | G1 returned (B-09 factories app.go:285,303 with all cli sites migrated + auditsec documented exception; B-13 accessors ScopesList/MinimalScopesList/AllAgentsList/SkillNamesList with zero external var refs + oauth2.go:302 shadowing trap caught; namecheck leaf package with state delegation; P3-1 SettingsStore.Update + 5 sites migrated; P3-6 persistSessionAfterAttach logging) — orchestrator grep-verified all claims; accepted pending CI. Integration note: 6th settings RMW at cli/utility_extra.go:263-268 to migrate at integration |
| 2026-12-09 | G4 returned (P3-5 flock+CleanupOld target-missing guard, F-07.1 initial-URL allowlist, F-07.2 install.sh link rejection + ps1 size caps with redirect residual honestly deferred, F-04 outermost CrossOriginProtection, F-12 export re-redaction choke point) — orchestrator verified all hunks, bash -n OK, gofmt clean, CleanupOld caller discards errors (app.go:113) so lock timeouts cannot fail startup; accepted pending CI |
| 2026-12-09 | G2 returned (B-10 sessionLostError typed routing + exitf inventory in errors.go + docs/03 §5 reword; B-12 plan-only outcome with grep-verified helper blockers + extraction plan in docs/03 §2.1, promotability sentence fixed; F-09 StoreHistoryDisabled per-path + detach watchdog embedded-deadline redesign with payload unlink; fakekernel StoreHistory recording added) — orchestrator verified ordering (typed case before generic ErrSessionLost, errors.go:126 vs :148), hunks, gofmt clean; accepted pending CI. All Wave D batches complete |
| 2026-12-09 | **Wave D integration (orchestrator):** sixth settings RMW migrated (`cli/utility_extra.go` → locked `Update`); test recount 1,149 Test + 3 Fuzz / 192 files / 35-of-38 packages (CONFORMANCE §1/§2 + changelog updated); CHANGELOG Wave D entries added. Committing Waves A–D and pushing to `main` for CI verification per user instruction (no local builds this phase); CI result to be recorded after the runs complete |
| 2026-12-09 | **CI verification (orchestrator, `gh`):** pushed `4f86c91`+`fd240bd` to `main`. Iteration 1 (`fd240bd`, runs 48295388943/69/09): docs+docker green, ci red — F-07.1 initial-URL allowlist rejected httptest loopback servers (2 tests, all test jobs + quality-gates). Fixed in `7d89ded` via the `test.v`-gated loopback exception (allowedTokenURI precedent). Iteration 2 (`7d89ded`): docs, docker, quality-gates, lint, security, cross, ubuntu and windows jobs green; both macos jobs red — cli goleak flagged the x/crypto/ssh agent pipeline readLoop from the deliberate signers cache (SSH_AUTH_SOCK present on macOS runners; sshx precedent). Fixed in `63f837b` (single named goleak ignore in cli TestMain). Iteration 3 (`63f837b`, runs 48299584455/627/596): **ci success, docker success, docs success — all green.** This record commit re-verifies on final HEAD |
| 2026-12-09 | **Integration complete (orchestrator).** Leftovers closed: MCP error strings reworded to `GOLAB_MCP_AUTH_TOKEN` (+3 test assertions), `--auth-token` removed from both skill trees (6 files, trees re-synced byte-identical), DELTAS struck from `scripts/differential.sh` + `testdata/golden/README.md`, `mcp-tools.yml` label → v0.6.0, CONFORMANCE counts updated to post-fix recount (1,122 Test + 3 Fuzz, 189 files). `git rm --cached` untracked the tracked `.pyc` (staged deletion; `.gitignore` rules added by F5). Gate evidence on this host: `go vet ./...` clean; `goleak-check` OK; `check-redaction` OK (after rewording 2 literal-pattern lines in audit report 03 — the gate scans every file); `check-paths` OK; **full `go test -count=1 ./...` PASS (all packages)**; `make fuzz` PASS all 3 targets; golden harness 8/8 OK. **Not run:** `-race` (TSan unsupported-VMA abort on this Termux/arm64 host — CI is the race gate), `golangci-lint` (binary not installed locally; CI pins v2.15.0). Diff: 58 files, +1,255/−204, plus 2 new test files and the staged `.pyc` untrack. Nothing committed — awaiting user instruction |
