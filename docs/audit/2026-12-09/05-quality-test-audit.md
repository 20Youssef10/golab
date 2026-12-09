# Workstream 5 — Quality & test audit (2026-12-09, HEAD `3d9b024`)

> Owner: `quality/qa-lead`. Read-only audit; no code changed, no full suite run
> (parallel agents). British English. Severity tags: **HIGH** = gate or claim
> materially false in the dangerous direction; **MEDIUM** = gate weaker than
> documented or a current doc factually wrong; **LOW** = drift/staleness that
> does not change a release decision. Code wins over docs throughout.

## 1. Headline verdict

The test estate is **larger and better wired than `docs/CONFORMANCE.md`
claims** — every stale count *understates* reality, so the drift is not
self-serving. The dishonesty risks are narrower and specific: (a) a fuzz
"nightly long gate" is documented in two places where no such workflow
exists, and one of three fuzz targets is silently excluded from the CI
smoke; (b) `internal/update`'s goleak check is a single-test `VerifyNone`
whose own comment overstates what it proves; (c) `AGENTS.md` still asserts
`testdata/golden/` is empty when eight scenarios are checked in. No
fake-as-live-proof overclaim was found anywhere in test comments or docs.

## 2. Recomputed metrics (claimed vs actual at `3d9b024`)

Method (stated so the orchestrator can reproduce): `rg '^\s*func Test' --glob
'*_test.go'` over the tree; `find . -name '*_test.go'`; `go list ./...` and
`go list -f '{{.TestGoFiles}} {{.XTestGoFiles}}'`. Note `func TestMain`
matches the `Test*` pattern, so both including- and excluding-TestMain
figures are given.

| Metric | CONFORMANCE claim (§1/§2, 2026-12-02) | Actual at HEAD | Verdict |
|---|---|---|---|
| `Test*` functions | 664 (with `Fuzz*`) | **1,108** top-level `func Test` (incl. 7 `TestMain`); **1,101** real tests | STALE (understates by ~67%) |
| `Fuzz*` functions | (in the 664) | **3**: `runtime.FuzzDecodeFrame`, `render.FuzzSanitize`, `repl.FuzzSanitize` | — |
| Test+Fuzz total | 664 | **1,104** (1,101 + 3; 1,111 if `TestMain`s counted) | STALE |
| `*_test.go` files | 103 | **187** (177 `TestGoFiles` + 10 `XTestGoFiles`) | STALE |
| Packages with tests | 23 | **34** of 37 total (35 `internal/` + 2 `cmd/`) | STALE |
| Total packages (`go list ./...`) | 25 | **37** | STALE |
| Subtests (`t.Run`) | not stated | 195 call sites | — |
| Benchmarks / Examples | not stated | 0 / 0 | — |

Every figure in CONFORMANCE §1 L1 and §2 ("664 … in 103 `_test.go` files
across 23 packages (25 total)") is stale. None overstates. **Severity LOW**
for the numbers themselves; the fix is a one-line recomputation (this
table), but §2's porting estimate was anchored to the old counts (§7).

Per-package test-file leaders (`find`, own directory): `cli` 61 files /
388 `Test` functions (35% of all tests — concentration risk, §9),
`sshx` 13, `runtime` 12, `update` 12, `auth` 11, `repl` 7, `state` 6,
`mcpserver` 6 (2 internal + 4 external `mcpserver_test`), `contents` 5,
`colabapi` 5 (2 + 3 external). Packages with **no tests at all**:
`cmd/golab`, `cmd/golab-mcp`, `internal/testutil/fakekernel` (the other two
fakes have self-tests; `fakekernel` is exercised only indirectly).

## 3. Coverage gate — config/intent audit (no profile regenerated, per constraints)

Evidence: `scripts/coverage-gate.sh`, `Makefile:45-50`, `ci.yml:105-111`,
CONFORMANCE §3, `docs/07` §11 (line 156).

- **Gate list is real: 15 packages.** `packages=(colabapi runtime state sshx
  auth platform app mcpserver agentinstall detach update budget auditsec
  doctorfix cli)` (script line 43). CONFORMANCE §3's "fifteen" is correct.
- **Floor vs target:** script default `COVERAGE_MIN:-80`; CI passes
  `vars.COVERAGE_MIN || '70'` (`ci.yml:111`). AGENTS.md "floored at 70 via
  `COVERAGE_MIN` (target 80)" is **accurate for the CI job**.
- **Ratchets exist as documented:** 12 packages carry `ratchet_min` floors
  2–3 points below the 2026-12-08 measured values (platform 38 vs 40.6,
  app 71 vs 73.7, state 75 vs 77.8, sshx 77 vs 79.1, mcpserver 83 vs 85.7,
  agentinstall 81 vs 83.0, detach 74 vs 76.6, update 78 vs 80.2, budget 86
  vs 88.6, auditsec 79 vs 81.0, doctorfix 77 vs 79.1, cli 78 vs 80.8).
  `COVERAGE_MIN_<pkg>` overrides a ratchet; the global floor deliberately
  does not apply to ratcheted packages. By construction the gate passes on
  the tree it landed on — it is a **non-regression ratchet, not an 80%
  gate**, and the script header says so plainly. Honest.
- **Finding C1 (LOW):** CONFORMANCE §3's sentence structure double-counts
  `state`/`sshx`: "the five `docs/07 §11` targets … at the global floor …
  plus ratchets … for `platform`, `app`, `state`, `sshx`, …". In the script,
  only **three** packages sit on the global floor (`colabapi`, `runtime`,
  `auth`); `state`/`sshx` are ratcheted below 80. The parenthetical "(floor
  70, target 80)" therefore applies to 3 packages in CI, not 5.
- **Finding C2 (LOW, unverified not false):** the 2026-12-08 measured
  percentages in §3 and the script header could not be re-measured under
  the no-full-suite constraint; the ratchet margins (2–3 pts) mean modest
  drift since 2026-12-08 would still pass. The 100% error-mapping-table
  gate (`docs/07` §11) remains TODO, as CONFORMANCE admits.
- Script mechanics checked: statement-weighted aggregation by
  `internal/<pkg>`; missing profile entry = 0% = FAIL; FAIL comparison via
  `awk BEGIN exit !(p<m)` is correct. Coverage runs only on
  `ubuntu-latest` in CI, so the `parts[m-2]/parts[m-1]` path split is safe.
- `docs/07` line 14 still calls the §11 gates "advisory at v0.2.0" — stale
  against the hard CI gate. **LOW.**

## 4. Goleak — wiring verified by grep + file read

Evidence: `scripts/goleak-check.sh`, `Makefile:57-59`, `ci.yml:119-121`,
the seven `TestMain`/`TestNoGoroutineLeaks` definitions.

| Package | Mechanism | Checked how |
|---|---|---|
| `runtime` | `goleak.VerifyTestMain(m)` | end-of-suite |
| `sshx` | `VerifyTestMain` + ignore x/crypto/ssh agent `readLoop` | end-of-suite |
| `repl` | `VerifyTestMain` + ignore regexp2 `runClock` | end-of-suite |
| `cli` | `VerifyTestMain(m)`, no ignores | end-of-suite |
| `auth` | `VerifyTestMain(m)`, no ignores | end-of-suite |
| `mcpserver` | `VerifyTestMain` + ignore SDK `streamableServerConn.Read`; fake-golab harness mode exits before tests | end-of-suite |
| `update` | `goleak.VerifyNone(t)` inside lone `TestNoGoroutineLeaks` | **single test only** |

`go.uber.org/goleak` is a direct dependency (script greps `go.mod`; claim in
CONFORMANCE §1 L7 verified). No `t.Parallel()` in any goleak package (grep
empty), so the documented VerifyTestMain/`t.Parallel` confusion does not
apply here. Ignores are narrowly scoped to named library functions with
rationale comments — good practice.

- **Finding G1 (MEDIUM): `update`'s check is near-vacuous and its comment
  overclaims.** Per the upstream goleak README (fetched
  `raw.githubusercontent.com/uber-go/goleak/master/README.md`, 2026-12-09):
  `VerifyNone` verifies "no unexpected goroutines running at the end of **a
  test**", whereas `VerifyTestMain` runs "at the end of every test package".
  `internal/update/testmain_test.go`'s comment — "fails on any goroutine
  left behind by the tests in this package" — is therefore **false**: leaks
  from tests before it are in its baseline, leaks from tests after it are
  never checked. The package has 12 test files / 77 tests and real
  `httptest` servers. The constraint (existing `TestMain` in
  `helpers_test.go` for the fake-binary harness) is real, but
  `VerifyTestMain` could be called from that existing `TestMain` instead.
- **Finding G2 (LOW):** `scripts/goleak-check.sh` is a string-presence grep
  (`goleak.VerifyTestMain` anywhere in `*_test.go`, even commented out). It
  proves wiring *intent*, not execution; execution proof is the
  `go test -race ./...` job. CI comment at `ci.yml:119-120` states this
  accurately. Acceptable, but the script's PASS alone should never be cited
  as leak-freedom evidence.
- **Finding G3 (LOW):** AGENTS.md line 24 lists goleak as wired in
  "`runtime`/`sshx`/`repl`/`update`" — stale; `cli`/`auth`/`mcpserver` were
  added in Wave-2 (Makefile line 57 and CONFORMANCE §1 L7 are current).
  Direction is again an understatement.
- CONFORMANCE §6 item 6 repeats the four-package list — same staleness.

## 5. Fuzz — inventory and wiring

Three targets exist; only two are fuzzed by `make fuzz`:

| Target | Seeds (`f.Add`) | In `make fuzz`? |
|---|---|---|
| `internal/runtime.FuzzDecodeFrame` (`frame_test.go:106`) | 4 | ✅ 10 s |
| `internal/render.FuzzSanitize` (`sanitize_test.go:210`) | 9 | ✅ 10 s |
| `internal/repl.FuzzSanitize` (`sanitize_test.go:132`) | 8 | ❌ **never fuzzed** |

- **Finding F1 (MEDIUM): the "nightly long gate" does not exist.** Both
  `Makefile:61` ("nightly workflow does the long run") and `ci.yml:117`
  ("nightly workflow runs the long gate") promise a long fuzz run. Grep of
  all seven workflows (`ci`, `docker`, `docs`, `live-e2e`, `qemu-smoke`,
  `release`, `termux-nightly`) finds fuzz references **only** in `ci.yml`'s
  `make fuzz` step. `termux-nightly.yml` is a disabled skeleton with no
  fuzz step (read in full). `docs/07` L7's "fuzz ≥1 h" requirement is
  unmet; CONFORMANCE L7's 🟡 + "10 s fuzz smoke" is the honest statement.
- **Finding F2 (LOW):** `make fuzz` comment "both seed corpora" predates
  the third target. `repl.FuzzSanitize`'s seeds still execute as unit
  tests under `go test ./...` (seed corpus runs without `-fuzz` — inferred
  from Go fuzzing semantics; not separately verified this round), but the
  target gets zero fuzzing time in CI. Either add it to `make fuzz` or
  record why the REPL sanitiser is excluded.
- Fuzz targets themselves are well-formed (idempotence + invariant
  assertions, hostile seeds incl. OSC/DCS/C1 controls).

## 6. Fakes — capability, breadth, honesty

All three fakes exist with genuine fault injection:

- `fakecolab` (`Fault{Method, PathContains, Status, Body, Delay, Hang,
  Times}`; `Times:-1` = always; XSRF-aware; Public API LRO specs): used by
  **18 test files in 5 packages** (`cli` 10, `colabapi` 3, `app` 2,
  `doctor` 1, self 2).
- `fakekernel` (scripted `Step{Delay, Channel, MsgType, Parent, Buffers}`;
  `FailCreates(n)`, `HangFirstREST(n)`, `SetAlive`, `SetUnauthorized`;
  records requests/executions/inputs): **16 files in 2 packages**
  (`cli` 13, `runtime` 3). No self-tests (only untested package besides
  `cmd/*`) — **LOW**: its binary-frame/script machinery is proven only
  through consumers.
- `fakesshd` (`Failure{Status, Body}`, `UpstreamFailure()` presets for
  400/401/403/404/429/502; bridges to a real `x/crypto/ssh` server; records
  pty/window-change/env/exec): **11 files in 3 packages** (`sshx` 8,
  `cli` 2, self 1).

No fake is imported by non-test code (grep clean). **Honesty check: clean.**
No test comment claims live proof from fakes (grep for "live proof" /
"verified live" over `*_test.go` returns only unrelated hits); CONFORMANCE
L2 🟡 ("scenario split across package tests, not one entry point") was
verified — no `Test*Scenario/EndToEnd/FullLifecycle` function exists.
`testdata/compat/upstream.json` correctly self-labels "NOT a live capture
of the upstream Python CLI; fakes are not live proof". The project rule
"fakes ≠ live proof" is genuinely observed in the tested tree.

## 7. Golden / wire / DELTAS — the tree has moved; two docs have not

On-disk evidence (`find testdata -type f`, complete listing):

- `testdata/golden/`: **eight scenarios** — `version`, `help-version`,
  `readme`, `skill`, `compat-report`, `audit-local`, `state-report`,
  `doctor-config` — each with exactly `{cmd, stdout, stderr, exit}` (32
  files) + `README.md` + `.gitkeep`. `scripts/golden.sh` runs all of them
  (no-arg mode discovers `testdata/golden/*/` with a `cmd` file);
  `ci.yml:114` runs `bash scripts/golden.sh` after `make build`;
  `make golden` exists. **CONFORMANCE §1 L3's "eight byte-exact fixtures"
  is TRUE.**
- `testdata/wire/`: only `README.md` + `.gitkeep` — **zero fixtures**, as
  both docs say. `--scenario wire` exits 1 by design ("no fixtures yet;
  HUMAN REQUIRED"). Consistent.
- `DELTAS.yaml`: **absent** (`find . -iname '*delta*'` empty). `golden.sh`
  never reads it; `testdata/golden/README.md:18` admits "(to be added)";
  `differential.sh:90` only *mentions* filing entries there.

- **Finding W1 (MEDIUM): AGENTS.md line 29 and CONFORMANCE §6 item 2 are
  factually wrong today.** Both state "`testdata/wire/` and
  `testdata/golden/` contain only READMEs — zero fixtures." True for
  `wire/`, false for `golden/` since the v0.5.0 bundle (`3523cb5`). A
  contributor following AGENTS.md would believe L3 is empty scaffolding.
- **Finding W2 (LOW):** CONFORMANCE L3's requirement cell lists
  "`DELTAS.yaml` + `-update`" and AGENTS.md describes recording divergences
  in `DELTAS.yaml` as if the workflow existed; the harness has no DELTAS
  enforcement (an unlisted diff cannot "fail CI" via DELTAS because no code
  reads the file — it fails via byte-diff, which is stricter but
  undocumented as such). The 🟡 grade and README "(to be added)" keep this
  from HIGH.

## 8. Upstream porting matrix (§2) — methodology sanity

- Per-test upstream-name comments **are present and specific**: 77 of 187
  test files (41%) contain upstream references; 297 lines match. Spot
  samples are genuine ports, not boilerplate: e.g.
  `history_test.go:51` "Ports upstream
  tests/test_history.py::TestHistory::test_log_and_get_history",
  `contents` recursive/upload-safety files cite
  `test_contents.py::test_upload_dir_*` per test, `colabapi/client_test.go`
  header lists `test_client.py::test_client_assign_new`. Several files
  honestly mark Go-specific tests "No upstream Python test covers this"
  (`client_limit_test.go:7`). This satisfies the *checkable* half of the
  test-first rule.
- **Test-first compliance itself is not auditable post-hoc** from the tree
  (no RED-phase evidence survives); only comment presence + git history
  could hint at it. Noted as a structural limit, not a defect.
- The "~200–240 of 373 (~55–65%)" estimate: CONFORMANCE labels it
  "intent-level, estimate" and "Lower-confidence" — honest framing. It
  **cannot be recomputed from this repo**: the upstream corpus is not
  vendored (upstream counts 36 files / 373 tests taken on trust;
  `testdata/compat/` is a self-snapshot of golab's own tree, explicitly
  not upstream ground truth). With the test count now 1,104 (not 664),
  the estimate's denominator reasoning should be re-derived per-test
  before it is cited again. **LOW** (labelled estimate; risk is secondary
  citation as fact).

## 9. CI gates — `make check` vs `ci.yml`, claim by claim

| Claim | Evidence | Verdict |
|---|---|---|
| `make check` = vet + race tests + lint + redaction + paths | `Makefile:29` `check: vet test lint redaction paths`; `test` = `go test -race -count=1 ./...` | ✅ exact |
| 6 OSes | `ci.yml:23` `[ubuntu-latest, ubuntu-16.04-arm→24.04-arm, macos-latest, macos-15-intel, windows-latest, windows-11-arm]` (list as written: `ubuntu-24.04-arm`) | ✅ |
| `windows-11-arm` drops `-race` | `ci.yml:37` `TEST_FLAGS` conditional; bash shell note for PowerShell | ✅ |
| golangci-lint v2.15.0 pinned in CI | `ci.yml:62` `version: v2.15.0`, action SHA-pinned | ✅ (local `make lint` is unpinned — **LOW** drift risk) |
| Actions pinned to full SHAs; govulncheck pinned | checkout/setup-go/lint/upload-artifact by SHA; `GOVULNCHECK_VERSION: v1.9.0` | ✅ |
| `goleak-check` hard CI gate | `ci.yml:121` runs script; execution via test job's TestMains | ✅ (with G2 caveat) |
| Coverage gate in CI | `ci.yml:108-111` `make coverage` + gate with `COVERAGE_MIN` | ✅ |
| Golden in CI | `ci.yml:113-116` build + `golden.sh` | ✅ |
| Fuzz smoke in CI | `ci.yml:118` `make fuzz` | ✅ for 2 of 3 targets (F2); "nightly long gate" ❌ (F1) |

CI does not run `make check` as a single unit; it splits the same steps
across `test`/`lint`/`security`/`quality-gates` jobs and *adds*
`govulncheck`, `go mod verify`, coverage, golden, fuzz and goleak-check.
The union is a superset of `make check`; no documented gate is missing
from CI except the fictional nightly fuzz (F1). CONFORMANCE L7's summary
("pins actions, runs golangci-lint, pinned govulncheck, go mod verify,
both shell gates, 10 s fuzz smoke and a coverage gate") is accurate.
CONFORMANCE header date (2026-12-02) vs §3 measurements (2026-12-08) —
**LOW** staleness.

## 10. Flake risks

Sleep inventory: 26 `time.Sleep` call sites in `*_test.go` (grep). History
shows the known problem was found and fixed properly:

- **Contents per-request timeout (fixed, evidence of good practice):**
  `1a62b03` widened margins → `c34ca21` "gate-paced per-request-timeout
  test (no server sleeps)" → current `race_stream_test.go:90-100` paces
  requests through a test-owned channel gate (200 ms apart vs 450 ms
  budget, no server sleeps). `23a4782` similarly replaced a wall-clock
  parallelism assertion with observed in-flight overlap. This is the
  right pattern.
- **Remaining sleep-based tests (LOW each):**
  - `contents/contents_test.go` `TestContextTimeout`: server sleeps
    400 ms vs 30 ms context — 13× margin; wide but still wall-clock.
  - `cli/ssh_test.go:292` 500 ms sleep; `runtime/ws_test.go` 100 ms
    synchronisation sleeps (lines 61/75/106); `runtime/execute_test.go`
    40 ms sleeps. These are "let the peer reach the mutex" style waits —
    the classic loaded-CI flake shape, mitigated by generous margins.
  - `contents/upload_perf_test.go`: artificial per-request delay +
    comparative timing bound (per `d8c5060` commit message) — comparative
    design mitigates absolute-threshold flakes.
- **Wall clock:** 109 `time.Now()` calls in tests, overwhelmingly
  relative (`Add(-time.Hour)` etc. in `update`, `cli`) — sound. The one
  historical clock-dependence (`doctorfix` fixture) is fixed correctly
  via an injected `Now()` matching the fake FS clock
  (`doctorfix_test.go:61-64` comment explains the past failure). Residual
  risk sits in expiry-boundary tests (`update_test.go:81` boundary at
  `-CheckInterval`) under extreme clock skew — negligible.
- **Network/hostname:** no external-network or hostname dependencies
  found; loopback `net.Dial` only (`sshx/hostkey_test.go`). **`t.Chdir` /
  testdata mutation: none found** — `testdata/compat/` files are read-only
  (with a drift-guard test asserting embedded vs file snapshot equality,
  `compat_test.go:76-78` — exemplary).

## 11. Test-execution evidence (this round)

Per constraints, no full suite and no `make check` were run. One cheap
package was executed to confirm the harness runs at HEAD:

```
$ go test ./internal/version -count=1 -v
=== RUN   TestNumberMatchesLatestChangelogRelease
--- PASS: TestNumberMatchesLatestChangelogRelease (0.00s)
PASS
ok  github.com/20Youssef10/golab/internal/version 0.040s
```

Coverage percentages (§3), goleak execution, fuzz and golden outcomes were
audited by config/code inspection only and are labelled as such above; the
orchestrator should not cite this report as a green run.

## 12. Stale-doc list (fix in one CONFORMANCE/AGENTS.md pass)

1. CONFORMANCE §1/§2 counts: 664/103/23/25 → **1,104 (1,101 Test + 3 Fuzz) /
   187 files / 34 packages with tests / 37 total** (§2 above).
2. AGENTS.md:29 + CONFORMANCE §6.2: `testdata/golden/` "only READMEs" →
   eight scenarios checked in; `wire/` still empty (§7, W1).
3. AGENTS.md:24 + CONFORMANCE §6.6 goleak package list → add
   `cli`/`auth`/`mcpserver` (G3).
4. CONFORMANCE §3: five-on-global-floor → three (`colabapi`, `runtime`,
   `auth`); `state`/`sshx` ratcheted (C1).
5. `Makefile:61` + `ci.yml:117`: delete or implement "nightly long fuzz
   gate"; add `repl.FuzzSanitize` to `make fuzz` or document exclusion
   (F1/F2).
6. `update/testmain_test.go` comment: correct the `VerifyNone` claim or
   move the check into the existing `TestMain` via `VerifyTestMain` (G1).
7. CONFORMANCE header date 2026-12-02 → refresh with §3's 2026-12-08
   measurements; re-derive §2 estimate against 1,104 tests.
8. `docs/07` line 14 "advisory at v0.2.0" → gates are hard in CI (C2 note).

## 13. Commands run (reproducibility)

```
git rev-parse --short HEAD                      # 3d9b024
go list ./...                                   # 37 packages (35 internal + 2 cmd)
go list -f '{{if .TestGoFiles}}…' ./...         # 32 internal-test pkgs; +XTest = 34 with tests
go list -f '{{len .TestGoFiles}}' ./...         # sum 177; XTestGoFiles sum 10; total 187
rg '^\s*func Test' --glob '*_test.go' .         # 1108 (incl. 7 TestMain)
rg '^\s*func Fuzz' --glob '*_test.go' .         # 3 (runtime, render, repl)
rg '^\s*func Benchmark|Example'                 # 0 / 0
rg '^\s*func TestMain' --glob '*_test.go' .     # 7 packages
rg 'goleak\.' internal/                         # 6× VerifyTestMain + update VerifyNone
rg 't\.Run\(' --glob '*_test.go' internal       # 195
rg 'upstream' --glob '*_test.go' internal       # 297 lines / 77 files
rg 'fakecolab|fakekernel|fakesshd' imports      # 18 / 16 / 11 files (breadth §6)
find testdata -type f                           # golden 8×4 + wire README only; no DELTAS.yaml
rg 'time\.Sleep' --glob '*_test.go' internal    # 26 sites
rg 'time\.Now\(\)' --glob '*_test.go' internal  # 109
git log --oneline --grep=timeout/contents       # 1a62b03, c34ca21, 23a4782 (flake fixes)
go test ./internal/version -count=1 -v          # PASS (only package run, §11)
# external: goleak README fetched 2026-12-09 (VerifyNone vs VerifyTestMain semantics, §4 G1)
```

Files read in full: `docs/audit/2026-12-09/00-execution-plan-and-record.md`,
`AGENTS.md`, `docs/CONFORMANCE.md`, `Makefile`, `.github/workflows/ci.yml`,
`scripts/coverage-gate.sh`, `scripts/goleak-check.sh`, `scripts/golden.sh`,
`scripts/differential.sh` (head), `testdata/golden/README.md`,
`testdata/wire/README.md`, `.github/workflows/termux-nightly.yml`, all
seven goleak `TestMain`/`VerifyNone` definitions, fake package headers and
fault APIs.
