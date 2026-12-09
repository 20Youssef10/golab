# Scoped reviews dispatch record — accounts management & SSH enhancements (2026-12-09)

Orchestrator-owned record. HEAD under review: `cd34d9e` (post Wave A–D, CI
all green: ci 48302072173, docker 48302072069, docs 48302072147). Both
reviews are read-only (no code changes, no local builds — reading/grep and
the green CI evidence only), findings saved as below. British English.

| # | Review | Agent | Output | Status |
|---|---|---|---|---|
| 1 | Accounts management | `backend/authentication-engineer` | `01-accounts-management-review.md` | ✅ returned; orchestrator verified P1-1 (`importLegacy` oauth2.go:599 ungated; `clearsLegacyToken` exists only in logout.go:139), P2-2 (`accountHistoryBase` account.go:~316 wrong-base case), P2-3 (factory omits `PromptWriter`, app.go:71-73/219 vs factory :285) in source; prior B-09/P3-2/WS4 marked closed |
| 2 | SSH enhancements | `elite/principal-code-reviewer` | `02-ssh-enhancements-review.md` | ✅ returned; orchestrator verified P2-1 (empty identity early-return ssh.go:207, runner-side resolution), P2-2 (`signal.Reset` lifecycle.go:18 + synchronous `teardown.Run(context.Background())` runner.go vs root `os.Exit(130)` root.go:295), hostkey `{}` P3 (hostkey.go:243-247) in source; Approve-with-notes, no P0/P1 |

## Fix engagement (user-approved 2026-12-09: all P1/P2, both scopes)

Same rules as the Wave A–D rounds: test-first in code, no local builds,
commit + push to `main`, CI verification loop until green. P3 items stay
backlog except where a P2 fix naturally bundles them (SSH E2 includes
`--explain`-first ordering and the fresh-VM `--force` skip).

| Batch | Agent | Items | Owned files |
|---|---|---|---|
| H1 | `backend/authentication-engineer` | Accounts P1-1 (legacy-import guard), P2-2 (history base), P2-3 (factory PromptWriter), P2-1 (profile provider: reject conflicting add + clear-by-profile + ADC-shared docs) | `internal/auth/oauth2.go` (+tests), `internal/app/app.go` (factory), `internal/cli/account.go` (+tests), `docs/10-accounts-and-web-sessions.md` |
| H2 | `elite/principal-code-reviewer` (implementing) | SSH P2-1/E2 (mode-aware pre-allocation identity incl. empty, `--explain` first, skip stale-kill on fresh VM), P2-2/E1 (single second-signal owner, async dispatch, bounded teardown) | `internal/cli/ssh.go`, `internal/sshx/{runner,lifecycle,keys,session,proxy}.go` as needed (+tests), `internal/cli/root.go` only if signal wiring requires (list it) |

| 2026-12-09 | User approved fixing all P1/P2 (both scopes). Batches H1 (accounts: P1-1, P2-1 interim profile-provider semantics, P2-2, P2-3) and H2 (SSH: E2/P2-1 identity, E1/P2-2 signals) launched; commit/push/CI loop to follow |
| 2026-12-09 | H1 returned; orchestrator verified legacy-import gate (oauth2.go `clearsLegacyToken`), factory `PromptWriter` forwarding + `NewAuthProviderForProfile`, config-dir `accountHistoryBase`, add-time conflict rejection + clear-by-profile — accepted pending CI (no local builds per instruction) |
| 2026-12-09 | H2 returned; orchestrator verified explain-first ordering + always-resolve mode-aware identity (`HasMatchingSigner`), fresh-VM kill skip, `OnSecondSignal` callback with nil-default Reset, async bounded (15s) teardown, restore gate — accepted pending CI. Residuals documented: root `os.Exit(130)` can still win the terminal-restore race (pre-existing Wave A behaviour), deferred normal teardown unbounded, no combined root+sshx in-process test (would exit the test binary) |
| 2026-12-09 | Integration: CONFORMANCE recount 1,165 Test + 3 Fuzz / 192 files; CHANGELOG accounts/SSH entries added. Committing and pushing to `main` for CI verification |
| 2026-12-09 | **CI verification (orchestrator, `gh`):** iteration 1 on `4a3cd21` — docs/docker green, ci red on `t.Getenv` compile error in new ssh test (blind-write; no such testing.T method) → fixed `d28537f` (shared home local). Iteration 2 on `d28537f` — all green except macos-latest `TestUploadDirJobsErrorStopsNewWork` timing flake (all 12 loopback PUTs raced ahead of error propagation; production dispatch verified correct) → deterministic gate fix `8b91ceb` (good PUTs held 50 ms; attempts bounded by bad + in-flight). Iteration 3 on `8b91ceb`: **ci success (48323049343), docker success (48323049787), docs success (48323049379) — all green.** This record commit re-verifies on final HEAD |

Scope guardrails for both: verify prior findings against current code
before calling them open (Wave A–D changed ssh proxy/key handling, account
construction factories, token clearing, host-key corruption handling);
distinguish defect / risk / enhancement; every claim with `file:line`
evidence; external facts (OpenSSH, x/crypto/ssh, keyring backends) verified
against current docs/web and cited, else labelled inferred; no secret
values printed, only locations/types.
