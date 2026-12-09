# Accounts management — scoped review (2026-12-09)

**HEAD:** `cd34d9e` (verified by `git log --oneline -3`). CI at HEAD is
green per `00-record.md` (ci 48302072173, docker 48302072069,
docs 48302072147); no local builds or tests were run, per the brief.
`gofmt -l` over the scoped packages is clean. All line references are to
HEAD. External-fact claims are labelled *inferred* where they rest on
platform behaviour rather than code in this tree.

## 1. Verdict summary

The accounts surface is fundamentally sound: names are allow-listed,
the registry is locked, atomically written and mode-checked, legacy
single-user installs are adopted without rewriting token or session
bytes, per-account sessions/settings/history isolation in `app.New`
holds, tokens are refresh-only at rest, and the Wave D factories
(`NewAuthProvider`, `AccountSessionStore`) are routed at every
production sign-in/lookup/store site. **Conditional GO for continued
use; fix P1-1 before relying on multi-account isolation for a fresh
legacy install, and P2-1/P2-2 in the next account-touching change.**
The worst defects are (a) the one-time legacy `token.json` import has
no per-account guard, so a named account's first sign-in can inherit
(and delete) the default account's legacy credential; (b) the stored
per-account `Provider` (and `Scopes`) are display-only — every
construction site uses the invocation-global `--auth`/`COLAB_AUTH`,
so `account add --provider adc`, ADC-global `account remove`, and
subsequent runs can silently act under a different identity than the
profile claims; (c) `accountHistoryBase` computes the wrong history
base when a non-active named account is removed while another named
account is active, leaving that account's history behind.

## 2. Prior-findings status

| ID | Status at HEAD | Evidence |
|---|---|---|
| **B-09 factory routing** | **Closed** (one residual bypass, see P2-3) | Sign-in `internal/cli/account.go:83`, lookup `:128` use `d.NewAuthProvider` (`internal/app/app.go:285`); warn/status stores use `d.AccountSessionStore` (`account.go:296`, `internal/cli/session.go:484`; factory `app.go:303`). Production `auth.New` remains only in `app.New` (`app.go:209`, active account, pre-cobra streams, legacy `--config` auth-dir rationale `:203-208`) and the factory. Production `state.NewStore` remains only in `app.New:169`, the factory `:304`, tests, and the documented `auditsec` exception (`internal/auditsec/auditsec.go:234-239`, read-only `List` on caller-resolved path). Residual: `defaultAccountClearToken` (`account.go:148`) still hand-builds `auth.Config` into `auth.ClearToken` (which re-enters `auth.New`, `internal/auth/logout.go:42`) — functional, but it bypasses the factory and drops streams/logger (see P2-1, P2-3). |
| **P3-2 probe resurrection** | **Closed** for Delete/ClearToken; incomplete lifecycle is new P3-1 | `Delete` nils `probeData` (`internal/auth/tokenstore.go:189`); tiered `ClearToken` nils it (`logout.go:123`); regression test `TestTieredStoreDeleteClearsCachedProbeData` (`tokenstore_test.go:295`). Account switch is safe: each `NewAuthProvider` builds a fresh `tieredStore` (fresh `probeOnce`/`probeData`, `app.go:285-297`). The process-wide `defaultKeyringProbeState` (`internal/cli/secrets.go:102`) caches only the sticky unavailable verdict and per-key flights (keyed by service+user, `:126`), never secret bytes beyond the in-flight value — as documented in AGENTS.md. |
| **WS4 credential-plane invariants** | **Closed**, residual lows = P3-7 | Control-plane bearer travels in the `Authorization` header only (tokeninfo `account.go:100`, `internal/cli/utility_extra.go:155`; `access_token` query param stripped `:147-149`); capture preserves the oauth2 transport (`utility_extra.go:89-96`, H-09); stored token persists refresh-only (`oauth2.go:74-92,571-594`); token/auth URIs pinned (`oauth2.go:37-44,184-193`); `--secret` refuses `oauth_token` (`secrets.go:193-214`). Residuals: two tokeninfo GETs use `http.DefaultTransport` (P3-7); bearer captured as plain `string` outside `Secret` (`utility_extra.go:86,116`) — never logged, library-shaped, info only. |
| **CONFORMANCE §2 auth porting gaps** | **Still open** (documented, not regressed) | §2 still estimates `test_auth`+`test_auth_adc`+`test_local_credentials` at ~25/43, "missing Linux locked-keyring family, cross-OS file-privacy/ACL, chmod-failure tolerance" (`docs/CONFORMANCE.md:77`); Windows ACL/device proof remains human-only (§6 item 7). At HEAD: keyring failure is modelled generically (fake errors/timeouts in `tokenstore_test.go`, `secrets_test.go`); no locked-Secret-Service-then-unlocked-in-one-process case, no chmod-failure injection, Windows mode checks explicitly skipped/no-op (`platform.go:137-142`). No regression; the gap is honestly recorded. |
| B-13 scope copies (supporting) | Closed | `scopes`/`minimalScopes` unexported (`internal/auth/scopes.go:23,45`); `ScopesList`/`MinimalScopesList`/`ScopeMode.Scopes()` return copies (`:34,53,111`); mutation regression test `scopes_mode_test.go:131`. No caller found mutating a shared slice (callers append-copy again, e.g. `oauth2.go:267`). |

## 3. Findings (severity-ordered)

### P1-1 — Legacy `token.json` import is not account-guarded: a named account can inherit and delete the default credential — *defect*

- **Where:** `internal/auth/oauth2.go:278-283` (call), `:599-624`
  (`importLegacy`); guard exists only for clearing,
  `internal/auth/logout.go:137-141` (`clearsLegacyToken`).
- **Trigger:** legacy Python `token.json` still present in the config
  dir (fresh upgrade) and the first Go invocation that reaches
  `HTTPClient` runs as a *named* account — e.g. `golab account add
  alice` (`account.go:83,88`) before any default-account command.
  `app.New` constructs providers lazily and imports nothing, so the
  named provider's `Load` misses, `importLegacy` reads the shared
  `token.json` (`oauth2.go:600`), **saves the default identity's
  refresh token into alice's store** (`:615-621`) and **deletes**
  `token.json` (`:622`).
- **Impact:** silent cross-account credential inheritance without
  consent; default account loses its one-time migration source.
  Directly contradicts the isolation contract in
  `docs/10-accounts-and-web-sessions.md:18-20,92-98` and the care
  taken in the clear path. Existing legacy tests only exercise the
  empty-user (default) configuration (`auth_test.go:615,650,673`).
- **Fix:** gate `importLegacy` with the same predicate as clearing
  (`p.clearsLegacyToken()`), or thread an explicit
  `allowLegacyImport` derived from `KeyringUser`. Test sketch:
  named-user provider + seeded `token.json` + empty keyring →
  `HTTPClient` must run remote flow / fail, `token.json` untouched,
  named store empty; default-user provider still migrates
  (`TestLegacyTokenFileMigrated` stays green). Effort **S**.

### P2-1 — Stored per-account `Provider`/`Scopes` are never honoured; the invocation-global provider silently wins — *defect*

- **Where:** profile written at `account.go:188-191` from the
  `--provider` flag (default constant `oauth2`, `:212`) and
  `d.Config.Scopes.Scopes()`; read only for display
  (`account.go:253-255,444-449`). Every construction uses the global:
  factory `app.go:287`, `app.New:210`, clear path `account.go:149`.
  ADC construction ignores account slots entirely (`auth.go:254-262`).
- **Triggers / impact:**
  1. `COLAB_AUTH=adc golab account add alice` (or `--auth=adc`):
     profile records `oauth2`, sign-in actually runs ADC discovery
     against the shared gcloud identity (`adc.go:62`), tokeninfo
     email (if any) is the ADC user's. The pre-sign-in banner also
     claims interactive OAuth consent is required (`account.go:194`)
     even for ADC.
  2. `--auth=adc golab account remove alice` where alice holds an
     OAuth token: `auth.ClearToken` short-circuits for ADC
     (`logout.go:38-41`), profile and token *file* are removed
     (`cleanup.go:47-49`) but the **keyring entry
     `oauth_token:alice` is orphaned**. Re-adding `alice` later
     resurrects the old refresh token with no consent (stale/rotated
     tokens then fail refresh and force re-consent, `oauth2.go:323-339`).
  3. Two `adc` profiles always share one gcloud ADC identity while
     their session files claim isolation; VMs bill to that identity.
  4. Stored `Scopes` are likewise inert: later invocations use the
     current `--scopes`/`COLAB_SCOPES`; a mode difference against the
     token's `RequestedScopes` forces re-consent (`oauth2.go:298-312`)
     rather than honouring the profile.
- **Fix:** make the profile authoritative — `NewAuthProvider`/
  `app.New` resolve provider (and scope mode) from the selected
  profile when set, falling back to the global flag/env; reject
  `account add` when `--provider` conflicts with the effective
  global provider until then; clear tokens by *profile* provider,
  not global. Document that ADC profiles share the machine gcloud
  identity (no per-account ADC isolation exists). Test sketches:
  add with mismatched flag/env must error or sign in per profile;
  `account remove` under global-ADC removes the named keyring entry
  (fake keyring assertion, cf. `account_token_test.go:86`); ADC
  profile stores no `oauth_token:<name>` entry. Effort **M**.

### P2-2 — `accountHistoryBase` deletes the wrong history tree for a non-active named account — *defect*

- **Where:** `account.go:316-321,379`; base fed to
  `account.RemoveLocalState` (`internal/account/cleanup.go:50-54`,
  joins `historyDir/name`). `app.New` sets `d.HistoryDir` to
  `<cfg>/history/<active>` for a named active account
  (`app.go:237`).
- **Trigger:** active=`alice`, remove `bob` (non-active, no
  `--force` needed). `currentAccountName(d)` is `alice` ≠ `bob`, so
  the helper returns `d.HistoryDir` = `history/alice`; cleanup then
  `RemoveAll`s `history/alice/bob` (non-existent) and **leaves
  `history/bob/` — session JSONL transcripts — behind**. The helper
  is only correct when the removed account is active-named or the
  active account is `default` (flat base).
- **Impact:** removed account's history survives removal
  indefinitely (privacy + disk); a stray nested dir may be deleted.
  The Wave 1 cleanup test calls `RemoveLocalState` directly with a
  correct base (`internal/account/wave1_test.go:12`), so the CLI
  wiring is untested for this case.
- **Fix:** derive the base from the config dir
  (`filepath.Join(dir, "history")` alongside `accountConfigDir`),
  never from `d.HistoryDir`. Test sketch: active=`alice`, seed
  `history/bob/x.jsonl` and `history/alice/y.jsonl`, run
  `account remove bob` → bob tree gone, alice tree intact.
  Effort **S**.

### P2-3 — `NewAuthProvider` drops `PromptWriter`; OAuth prompt corrupts structured stdout — *defect*

- **Where:** factory `app.go:285-298` omits `PromptWriter` (cf.
  `app.New:219`); `auth.New` then defaults the prompt to Stdout
  (`auth.go:299-300,335-340`); root sets `cfg.PromptWriter` only for
  json/ndjson (`internal/cli/root.go:128-130`); prompt written at
  `oauth2.go:461`.
- **Trigger:** `golab --output json account add alice` (or ndjson):
  the factory provider is built after `SetStreams` with
  `d.Stdout` = the agentout writer, so `Enter the authorization
  code:` is emitted into the machine-readable stdout stream. The
  main provider is immune (`promptSeparate` + `SetStreams`,
  `auth.go:313-333`); per-account providers are not registered for
  later `SetStreams` calls either, but in the CLI flow they are
  built inside `RunE`, after `PersistentPreRunE`, so construction
  time is the only issue.
- **Impact:** corrupt structured output on exactly the
  human-in-the-loop path structured mode exists to protect.
- **Fix:** forward `PromptWriter: d.Config.PromptWriter` in the
  factory (the `Deps.Config` copy already carries it). Test sketch:
  `Deps` with `PromptWriter`=capture, `--output json` harness,
  fake `accountSignIn` replaced by the real provider against a fake
  token server — assert prompt bytes land in the capture, stdout
  parses as one JSON document. Effort **S**.

### P3-1 — `tieredStore.Save` does not invalidate probe-cached bytes; `probeData` is unsynchronised — *defect (latent) / risk*

- **Where:** probe caches keyring bytes (`tokenstore.go:107-125`);
  `Load` returns them before re-reading (`:150-154`); `Save`
  (`:171-183`) writes keyring/file but never nils `probeData`;
  no mutex guards `probeData` (`:91-96`).
- **Trigger:** embedder/direct store use: keyring holds token A →
  `probe()` caches A → `Save(B)` succeeds → `Load()` returns stale
  A. CLI paths are safe today because `HTTPClient` always `Load`s
  (consuming the cache) before `save()` (`oauth2.go:270,329,339`),
  and account switches build fresh stores. Concurrent `Load`/
  `Delete` from the oauth2 transport goroutines would also race the
  unsynchronised field under `-race`.
- **Impact:** same family as P3-2, one operation later; latent
  wrong-credential return for library embedders.
- **Fix:** nil `probeData` in `Save` on success (both tiers) and
  guard the field with the existing `sync.Once` discipline (small
  mutex around cache read/write). Test sketch: seed keyring A,
  `Save(B)`, `Load()` must return B; concurrent Load/Save/Delete
  under `-race`. Effort **S**.

### P3-2 — Removal warning is post-clear, swallows store errors, and deletion of local records is the only trace of orphaned VMs — *risk*

- **Where:** `account.go:353-365` (clear token, then warn, then
  remove profile), `:295-311` (warn), `cleanup.go:39-42` (session
  store deleted); docs state the accepted semantics
  (`docs/10-accounts-and-web-sessions.md:93-95`).
- **Trigger/impact:** if `store.List()` fails (corrupt named
  sessions file), `warnAccountLocalSessions` returns silently
  (`:297-302`) and cleanup deletes the corrupt file anyway — the
  user is never told remote VMs may be orphaned. The warning also
  prints *after* the credential is destroyed, so a later refusal
  (race into `ErrActive`/`ErrLast` at `:367-376`) leaves a warned
  about but un-removed account with no token. Unlike `logout`
  (`internal/cli/logout.go:84-97`, blanks proxy tokens, keeps
  records), removal deletes the local record entirely.
- **Fix (enhancement):** warn before clearing; surface `List`
  errors as a hard stop unless `--force`; optionally require
  `--force` when local sessions exist. Test sketch: corrupt
  `sessions_alice.json` → remove refuses, profile+token intact;
  sessions present → warning precedes the fake clear-token call
  (order assertion). Effort **S–M**.

### P3-3 — Removing `default` is a cleanup no-op: stale sessions/settings/history resurrect on re-add — *risk*

- **Where:** `cleanup.go:30-32` (early return for default);
  `account.go:379` still calls it; token tiers *are* cleared first
  (`:355`), but `sessions.json` (with proxy tokens), `settings.json`
  and flat `history/` remain.
- **Trigger:** `account remove default --force` with another
  profile present, then `account add default` later: the new
  default profile silently re-adopts the old store, settings
  (`default_session`, capability cache) and history. By contrast a
  named profile's files are deleted (`cleanup.go:39-54`).
- **Impact:** cross-incarnation state leakage; stale proxy tokens
  on disk after an explicit removal (logout blanks them,
  `logout.go:88-90`).
- **Fix (enhancement):** either delete/blank default's local state
  on removal like named accounts (keeping the last-account guard),
  or rename-aside with a notice. Test sketch: remove default with
  seeded sessions → re-add default → store empty. Effort **S**.

### P3-4 — Explicit sessions override (`--config` / `COLAB_SESSIONS_FILE`) breaks named isolation and derived-path views — *risk*

- **Where:** `app.go:165-168` (override wins for any account,
  including named); `state.NewStore("")` resolves the env itself
  (`internal/state/state.go:122-125`, `internal/platform/platform.go:54-63`).
  Derived views ignore it: `account show` sessions path
  (`account.go:429`), `status --all-accounts` (`session.go:484`).
- **Trigger:** `GOLAB_ACCOUNT=alice COLAB_SESSIONS_FILE=shared.json
  golab …` → alice and default share one sessions file (same
  session names collide) while settings/history/tokens stay
  per-account — a composite nobody configured deliberately. With
  `--config`, `status --all-accounts` counts the *derived*
  `sessions.json` for default, not the actual store.
- **Fix (enhancement):** warn-or-refuse when a named account
  resolves to the shared override file; have
  show/all-accounts report `d.Store.Path()` for the active account.
  Effort **S**.

### P3-5 — Case-folded account names collide on case-insensitive filesystems — *risk (inferred)*

- **Where:** `nameRE` allows mixed case (`internal/namecheck/namecheck.go:13`);
  uniqueness is exact-string (`internal/account/account.go:218-226`);
  derived files differ only by case (`internal/account/names.go:45-59`).
- **Trigger:** profiles `Alice` and `alice` coexist in the registry;
  on Windows/macOS-default case-insensitive volumes *inferred*,
  `sessions_Alice.json`/`sessions_alice.json` (and token/settings
  siblings) are the same file — two accounts share state. Within a
  single sessions file the same case distinction is harmless; the
  account derivation makes it load-bearing.
- **Fix (enhancement):** case-folded uniqueness in `validateFile`
  and `Add`, or lower-case normalisation at validation. Effort **S**.

### P3-6 — `currentAccountName` never consults the registry it promises to fall back to — *defect (latent)*

- **Where:** `account.go:65-76` (comment claims registry fallback;
  code checks `d.Account`, then env, then `default`). Callers:
  `account show` (`:404`), doctor-fix/audit token path
  (`doctor.go:122,131`, `audit.go:44,54`), history base (`:317`).
- **Trigger:** injected/embedded `Deps` with empty `Account` and
  persisted active=`alice`: show/doctor/audit silently target
  `default`. Production `app.New` always sets `d.Account`
  (`app.go:161`), which masks this today.
- **Fix:** fall back to `r.Active()` (registry already to hand in
  most callers) or delete the claim and require `d.Account`.
  Test sketch: harness deps with active=`alice`, `Account=""` →
  `account show` prints alice. Effort **S**.

### P3-7 — Tokeninfo one-shot GETs bypass the tuned transport — *risk* (WS4 low, still open)

- **Where:** `account.go:101` and `utility_extra.go:156` both build
  `&http.Client{Timeout: 10s, Transport: http.DefaultTransport}`;
  the rest of the codebase uses `newBaseTransport()` with explicit
  dial/TLS/header/idle bounds (`auth.go:351-366`).
- **Impact:** bounded total time (client `Timeout`), so not a hang;
  but connect/TLS/header behaviour is environment-default rather
  than the project's explicit policy (AGENTS.md: every HTTP call
  gets explicit timeouts). Endpoint is a pinned https constant and
  the token travels header-only, so exposure is low.
- **Fix (enhancement):** share one tuned-transport helper for both.
  Effort **S**.

### P3-8 — `--secret` reserved-name denylist does not cover named-account credential identifiers — *enhancement*

- **Where:** `internal/cli/secrets.go:193-205` (static map:
  `oauth_token`, `token.json`, `oauth_token.json`); keyring users
  for named accounts are `oauth_token:<name>`
  (`internal/account/names.go:36-41`).
- **Assessment:** largely mitigated — `oauth_token:<name>` cannot
  pass `envKeyRE` (`internal/cli/helpers.go:78`, no colon), and
  `oauth_token_<name>` names a keyring user that does not exist.
  Still, the denylist documents only legacy identifiers; a prefix
  rule (`oauth_token` prefix, case-insensitive) would keep the
  guarantee if validation ever relaxes.
- **Fix (enhancement):** prefix check in `isReservedSecretName`.
  Test sketch: `--secret oauth_token_alice` and
  `--secret OAUTH_TOKEN:ALICE` refused before lookup. Effort **S**.

### P3-9 — Test evidence is thinner than the comments claim in places — *enhancement*

- `TestWave1AppSetStreamsPropagatesToAuth` discards its checker
  (`internal/app/wave1_isolation_test.go:66-83`, `_ = checker`) —
  it proves the interface exists, not that streams propagate.
  `TestNewAuthProviderWiring` (`app_test.go:296-306`) checks ADC
  construction/rejection only — no oauth2 keyring-user/file,
  streams or `PromptWriter` assertions.
- No tests for: legacy import under a named user (P1-1); provider
  mismatch add/remove (P2-1); history base with
  active≠removed-named (P2-2); structured-mode factory prompt
  (P2-3); `Save`→`Load` probe cache (P3-1); corrupt named store in
  `warnAccountLocalSessions`/`status --all-accounts` (P3-2 — the
  latter aborts the whole report, `session.go:488-491`); default
  re-add resurrection (P3-3); two-process registry/session flock
  contention (flocks exist — `account.go:103-116`, `state.go:139-150`
  — but only single-process; AGENTS.md brackets multi-process
  crash tests as a known §2 gap); keyring-unavailable *per account
  in one process* (fresh-store switch is untested end-to-end);
  Windows ACL paths (explicitly skipped, CONFORMANCE §6.7).
- **Fix (enhancement):** add the sketches named in P1-1…P3-3 plus a
  two-goroutine/two-process registry `Add` contention test and a
  corrupt-per-account-file status test. Effort **M** (spread across
  the fixes above).

## 4. Checked and clean

- **Naming/validation:** allowlist, 64-char cap, reserved Windows
  device names incl. dotted forms (`namecheck.go:13,42-45`);
  traversal impossible (`account/names.go:9-18,23-31` collapse is
  defence-in-depth; CLI validates before derivation).
- **Registry:** flock with 10 s bound (`account.go:103-116`);
  symlink/TOCTOU/mode refusal on load (`:161-209`); corrupt or
  newer-version registries abort, never reset (`:38-54,211-232`);
  atomic 0600 writes via shared helper (`:243-250`,
  `platform/atomicwrite.go:19-49`). (No `.bak` sidecar unlike
  sessions — recovery is manual; noted under §5 enhancements.)
- **Legacy adoption:** `Ensure` creates only the registry; token and
  session bytes untouched (`account.go:130-147`; tests
  `account_test.go:16`, `app/account_test.go:17`).
- **Isolation in `app.New`:** sessions/settings/history/token slots
  per account for named profiles, legacy paths for default
  (`app.go:165-181,205-221,237`); unknown/unsafe `--account` aborts
  (`:155-160`).
- **Token tiers:** per-account keyring user + 0600 fallback file;
  symlink/FIFO refusal and mode self-heal on read
  (`tokenstore.go:248-289`); named clear leaves legacy tiers intact
  (`logout.go:72,137-141`; `account_token_test.go:86`).
- **Scope accessors:** copies everywhere (B-13, §2 above); mode
  change forces re-consent (`oauth2.go:298-312`).
- **Tokeninfo hygiene:** header-only bearer, pinned endpoint,
  body-capped decode, failures carry status only
  (`account.go:95-117`, `utility_extra.go:140-175`); best-effort
  email never fails `account add` (`account.go:199-206`;
  `wave_remaining_d_test.go:74`).
- **`status --all-accounts`:** local-only, no credential touched
  for other profiles, factory-routed stores, conflicting-flag
  usage errors (`session.go:460-556`).
- **doctor/audit (H-07):** active-account paths from injected
  `Deps`, never platform defaults (`doctor.go:107-135`,
  `audit.go:28-57`).
- **Logout plane discipline:** clears active account's tiers,
  blanks proxy tokens, resets capability cache, no revoke call,
  no VM stops (`logout.go:31-104`).

## 5. Accounts-surface map

Precedence (account): `--account` flag (root default seeded from
env, `root.go:93,224-225`) > `GOLAB_ACCOUNT` > registry `active`
(`app.go:148-154`). Precedence (config dir): `COLAB_CONFIG_DIR`
(`platform.go:27-29`) > platform default; `app.Config.ConfigDir`
exists for embedders/tests only (root never sets it). `--config` /
`COLAB_SESSIONS_FILE` override the sessions file for *every*
account (P3-4). `COLAB_AUTH`/`--auth` and `COLAB_SCOPES`/`--scopes`
are global per invocation, **not** per account (P2-1).

| Command / path | Construction | State files touched |
|---|---|---|
| `account add NAME [--email --provider]` | `NewAuthProvider` (`app.go:285`) → `HTTPClient`; tokeninfo lookup via fresh provider + `captureBearerToken` (`account.go:123-141`) | `accounts.json` (profile first, `account.go:188`), keyring `oauth_token[:<name>]` / `oauth_token[_<name>].json`, email `Update` |
| `account list/use/show` | registry only (`account.go:45-63`) | `accounts.json` (+`.lock`) |
| `account remove NAME [--force]` | `auth.ClearToken` bypass (`account.go:148`) → warn via `AccountSessionStore` (`:296`) → `Registry.Remove` → `RemoveLocalState` (`cleanup.go:26`) | keyring+token file tiers; `sessions[_<name>].json(.bak/.lock)`, `settings[_<name>].json`, `history/<name>/` (P2-2/P3-3 caveats) |
| `logout` | active provider `TokenClearer` (`logout.go:43-49`) | active tiers, active `sessions*.json` proxy tokens blanked, active `settings*.json` cache |
| all session commands | `app.New` active resolution (`app.go:148-221`) | per-account sessions/settings/history as above; `accounts.json` ensured on every run |
| `status --all-accounts` | factory per profile (`session.go:484`) | read-only: every `sessions[_<name>].json` |
| `whoami` (hidden) | active `d.Auth` (`utility_extra.go:76-82`) | none (tokeninfo GET); **does not print account name** (`:186-199`) — see enhancement note below |
| `doctor --fix`, `audit` | active paths only (`doctor.go:127-135`, `audit.go:49-61`) | report/fix mode on active token/sessions/settings/accounts paths; other profiles uninspected (enhancement: iterate registry profiles in auditsec/doctorfix configs) |
| `doctor --section api`, `test-public-api` | active `ColabClient` (`doctor.go:55-64`, `utility_extra.go:255`) | active settings capability cache (per-account now) |

Shared (not per-account): `known_hosts.json` at config-dir root
(`doctor.go:133`) — deliberate host-key trust store; worth one line
in `docs/10` since §2 there implies broader isolation.

**Discoverability (WS1 A10, still open, cosmetic):** top-level
`golab use NAME` sets the default *session* (`internal/cli/use.go:19-20`)
while `golab account use NAME` sets the active *account*
(`account.go:267-268`); the Short texts are distinct but neither
mentions the other. Enhancement (S): one cross-reference sentence
in each `Long`, plus an `Account:` line in `whoami` output
(`utility_extra.go:186`) so the billing identity is visible without
`account show`. Registry recovery enhancement (S–M): keep an
`accounts.json.bak` beside the atomic replace (as sessions do,
`state.go:475`) so corruption is recoverable without hand-editing.

## 6. Commands used

- Read: brief (`00-record.md`), `docs/10-accounts-and-web-sessions.md`,
  `AGENTS.md`, `docs/CONFORMANCE.md`; all of `internal/account`
  (3 files + 2 tests), `internal/cli/account.go`,
  `internal/app/app.go` (+ tests), `internal/auth`
  (`auth.go`, `oauth2.go`, `adc.go`, `tokenstore.go`, `logout.go`,
  `scopes.go` + account/scope/tokenstore tests), plus
  `root.go`, `doctor.go`, `audit.go`, `logout.go`, `use.go`,
  `utility_extra.go`, `session.go` (status section), `secrets.go`,
  `platform.go`, `namecheck.go`, `auditsec.go`, `errors.go`.
- Grep: `NewAuthProvider|AccountSessionStore|auth.New|ScopesList|…`,
  `COLAB_CONFIG_DIR|GOLAB_ACCOUNT|--account|…`, `\.Provider`,
  `probeData|importLegacy|clearsLegacyToken`, `PromptWriter`,
  `WriteFileAtomic`, prior-finding IDs in `docs/audit/2026-12-09`.
- Shell: `git log --oneline -3` (HEAD `cd34d9e` confirmed),
  `gofmt -l` on scoped packages (clean), `git status --porcelain`.
  No builds, no tests, no network calls, no external-fact
  assertions beyond labelled *inferred* platform behaviour.
