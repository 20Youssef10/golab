# Security audit — 2026-12-09 (workstream 4)

> Owner: Security Lead (`security/security-lead`). Scope: whole repo at HEAD
> `3d9b024`, read-only. Method: invariant-by-invariant verification against
> the code as built, plus a hunt for surfaces the invariant list does not
> name. No live probes, no auth flows, no tokens were read or printed; any
> credential mentioned below is identified by location and type only.
> British English throughout.

## 0. Verdict

**Conditional GO. No Critical or High findings.** The AGENTS.md security
invariants are, with the exceptions below, genuinely enforced in code (typed
secrets, pinned OAuth endpoints, atomic state writes, signature-verified
updates, injection barriers) rather than merely documented. Two Medium
findings should be fixed or explicitly accepted before the next release:

1. The MCP HTTP bearer token can be supplied on the command line, where it
   is visible in the process list (F-01).
2. The budget guard silently does nothing when the requested profile is
   missing, so a spend guard the user believes is enforcing can be absent
   without any warning (F-02).

Everything else is Low or Info: defence-in-depth gaps, one known platform
limitation (Windows file ACLs), and VM-side persistence of injected secrets
that local redaction does not cover.

## 1. Evidence runs (commands actually executed)

| Command | Result |
|---|---|
| `git rev-parse --short HEAD` | `3d9b024` |
| `bash scripts/check-redaction.sh` | `redaction scan: OK`, exit 0 |
| `bash scripts/check-paths.sh` | `remote-path scan: OK`, exit 0 |
| `go test ./internal/logx -count=1` | `ok` (0.090 s) |
| `go test ./internal/auth -run 'TestPlanted\|TestAllowedTokenURI\|TestLoopbackTokenURI\|TestLoadClientConfig\|TestPinnedGoogle' -count=1 -v` | 8 pin tests pass, incl. planted `token_uri`/`client_id` ignored, loopback rejected in release-like binary |
| Python comparison of `go.mod` direct requires vs `DEPENDENCIES.md` | 29 direct; missing from DEPENDENCIES.md: none; extra rows: none |

Not run: `make check`/full race suite (orchestrator constraint), govulncheck
(verified as pinned CI configuration, §8.9), any live Colab/OAuth/release
flow.

Library facts verified externally: sigstore-go verifier options and
certificate-identity construction via Context7 (`/sigstore/sigstore-go`,
docs/verification.md — same `WithSignedCertificateTimestamps(1)` /
`WithTransparencyLog(1)` / `WithObserverTimestamps(1)` /
`NewShortCertificateIdentity(issuer, "", "", sanRegex)` construction the
updater uses). MCP SDK behaviour verified against the pinned module source
(`github.com/modelcontextprotocol/go-sdk v1.9.1`, `mcp/streamable.go` in the
module cache). go-keyring macOS behaviour verified against pinned module
source (`github.com/zalando/go-keyring v0.2.8`, `keyring_darwin.go`). Anything
not verified this way is labelled *inferred*.

## 2. Threat model (summary)

Assets: OAuth refresh token (long-lived control-plane credential); proxy
tokens in `sessions.json` (short-lived data-plane); MCP HTTP bearer token;
SSH private keys and agent signers; the signed-update trust chain; the
user's Colab compute-unit balance (money); local history/log files (which
can contain executed code and outputs).

Actors: local unprivileged users/processes on a multi-user host; a malicious
or compromised web page in the user's browser; a prompt-injected AI agent
driving MCP tools; a tampered/misconfigured local file (`sessions.json`,
`golab.yaml`, a planted token blob, a symlinked state file); a hostile or
compromised release/download server; the Colab VM itself (untrusted output
rendered on the user's terminal).

Trust boundaries: (a) process argv/env/logs vs other local readers;
(b) local disk (config dir) vs other local users; (c) CLI → Google control
plane (OAuth bearer); (d) CLI → VM data plane (proxy token, injected
secrets, executed code); (e) update/installer download → local executable
replacement; (f) MCP client → CLI subprocess → VM; (g) VM output → terminal.

## 3. Invariant verdict table

| # | Invariant (AGENTS.md) | Verdict | Key evidence |
|---|---|---|---|
| 1 | Secrets never in logs/argv/env dumps/errors; use `Secret` type | **Pass with Medium finding F-01** | `internal/logx/logx.go:21-49` (`Secret` renders REDACTED for `%v/%+v/%#v/%q`/slog), `:87-170` defensive `Redact`; `scripts/check-redaction.sh` OK. Exceptions: F-01 (MCP token flag), F-08 (plain-string token copies, Info) |
| 2 | No `InsecureSkipVerify`; no env/flag changes Colab hosts in release builds | **Pass** | Zero production `InsecureSkipVerify` (grep: only comments/docs and the scanner's own pattern). Token endpoint pinned `internal/auth/oauth2.go:39,207-226`; auth URI pinned `:44,230-249`; bundled config `internal/auth/oauth_config.json:3-9` (client-identity fields present; secret value not reproduced here). Loopback exception requires a `test.v` flag (`:211,234`), replicated in `platform.go:127`, `sshx/keys.go:400`, `cli/ssh.go:70`. No flag/env sets control-plane hosts in the CLI (`cli/root.go` env reads are booleans/paths only); library-level caveat F-10 |
| 3 | State writes only via `internal/state` (lock+temp+fsync+rename); corrupt aborts | **Pass** (Windows ACL: F-06 Low) | `internal/state/state.go:139-150` flock, `:428-470` temp+chmod 0600+sync+rename+dir-sync, `:354-385` corrupt → `ErrCorrupt`, `:313-352` symlink/TOCTOU refusal. Grep of all `os.WriteFile/CreateTemp` sites found no direct `sessions.json`/`settings.json` writes outside `internal/state` |
| 4 | Validate before allocation; never splice user strings into VM code | **Pass** (SSH key timing: F-03 Low) | Accelerators/scripts/notebooks/env validated before `Assign` (`cli/session.go:37-65,178-217`; `cli/run.go:340-408`; `cli/detach.go:42-111`; `cli/ssh.go:226-232` fingerprint). Injection barriers: `cli/helpers.go:63-74` `pyRepr`, `cli/automation.go:54-61` JSON+`json.loads`, `vmstat/vmstat.go:54-62` payload decode, `detach/detach.go:169-177`, `sshx/command.go:27-50` shellquote for multi-arg, persisting `path` vs `filepath` (§8.5) |
| 5 | Remote `path`, local `filepath` | **Pass** | `bash scripts/check-paths.sh` OK. Spot checks: `contents/recursive.go:125-152` remote normalisation, `:540-561` local containment; `detach/detach.go:286` local manifest via `filepath` |
| 6 | New dependency justification; `govulncheck` clean | **Pass** (config-verified) | 29/29 direct requires justified in `DEPENDENCIES.md` (script-compared). CI pins govulncheck v1.9.0: `.github/workflows/ci.yml:14,90-92`, plus `go mod verify` |
| 7 | Signed self-update chain | **Pass with Low findings F-05, F-07** | `internal/update/install.go:48-103` checksum+signature+SBOM before any mutation; `verify.go:153-194` Fulcio chain, Rekor, SCT, issuer+SAN pin (`:175-177` regex stops at `@refs/tags/v` — see §8.6); `sbom.go:36-52` predicate gate; `install.go:110-223` archive allowlist/bounded decompression/no member ever written except the binary; `http.go:88-109` redirect host allowlist. Release workflow identity pinned in the filename `release.yml` (`release.yml:8-14`) |
| 8 | Credential planes never conflated (bonus check from AGENTS.md boundaries) | **Pass** | Stored token persists refresh-only (`auth/oauth2.go:74-92,568-591`); `--secret` bridge refuses golab's own credential names case-insensitively (`cli/secrets.go:186-229`); `colab auth` runs a fixed VM-side snippet and never sends the local token (`cli/automation.go:36-37`) |
| 9 | STDERR diagnostics, typed errors, explicit HTTP timeouts (protocol conventions) | **Pass with Info F-11** | No `"404"`/`"401"` string matching in production code (grep clean). Timeouts explicit in `auth/auth.go:351-369`, `runtime/rest.go:32-45`, `sshx/wire.go:61-77`, `update/http.go:19-33`, `colabapi/client.go:161-230`. XSSI strip + GET-then-POST XSRF: `colabapi/client.go:299-310,401-512`. Two one-shot GETs use `http.DefaultTransport` (F-11) |
| 10 | Scope-mode safety (`full` token not reused under `minimal`) | **Pass** | `auth/oauth2.go:293-330` forces fresh consent on scope-set change; tested (`auth/scope_mode` tests; SECURITY.md scope item) |

## 4. Findings (severity order)

### F-01 — Medium — MCP bearer token accepted on the command line (argv disclosure)

- **Where:** `internal/cli/mcp.go:65-66` (`--auth-token` cobra flag);
  `internal/mcpserver/serve_flags.go:202-203` (same flag in the standalone
  shim/argv0 path). The env fallback `GOLAB_MCP_AUTH_TOKEN` exists
  (`serve_flags.go:111-116`) — the flag is purely an additional exposure.
- **Attack scenario:** the documented invocation
  (`README.md:110`, `docs/USAGE.md:611`) starts `golab mcp --transport http
  --auth-token <value>`. Any other local user (or any process able to read
  `/proc/<pid>/cmdline` / `ps`) on a multi-user host reads the token while
  the long-lived server runs, then calls billable/destructive MCP tools
  (allocations, `colab_exec`, stops) with `confirm:true` supplied by the
  attacker. This directly breached invariant 1 ("never reach … argv"),
  which the codebase otherwise treats as absolute (e.g. `--secret` values
  are deliberately never placed in argv, `mcpserver/runner.go:96-97`).
- **Impact:** full MCP tool authority for the token's lifetime on that host.
- **Remediation direction:** remove the `--auth-token` flag from both entry
  points (keep the env var, and consider a token *file* read with 0600
  checks); keep `--allow-interfaces` requiring a token (already enforced,
  `mcpserver/mcpserver.go:386-391`). Update README/USAGE/FAQ examples to the
  env form. If a flag must remain for compatibility, reject non-empty
  values with a message pointing at the env var.

### F-02 — Medium — Budget guard fails open on a missing profile

- **Where:** `internal/cli/budget.go:115-131` — `guardBudget` returns `nil`
  (allow, silently) when `LoadProfile` reports `os.ErrNotExist` **or**
  `budget.ErrProfileNotFound` (`:124-126`). The enforced fail-closed path
  (`:178-183`) only fires once a profile has actually loaded with
  `enforce: true`.
- **Attack scenario:** a user sets `GOLAB_BUDGET_PROFILE=strict` (or
  `--budget-profile strict`) believing allocations are reserve-floored, but
  `golab.yaml` is absent or lacks that profile (typo, moved checkout,
  `GOLAB_BUDGET_FILE` pointing elsewhere). `golab new/run/ssh` then allocate
  with **no warning at all**, past the reserve floor the user configured.
  Advisory mode being opt-in is documented design; *silent absence of an
  explicitly requested profile* is not.
- **Impact:** unexpected compute-unit spend; the spend-safety control gives
  false assurance precisely in the misconfigured case.
- **Remediation direction:** if a profile was explicitly requested
  (flag changed, or `GOLAB_BUDGET_FILE`/`GOLAB_BUDGET_PROFILE` set), a
  missing file/profile is a usage error (exit 2), like a malformed profile
  already is (`:127-129`). Keep the current silent no-op only for the
  never-configured default. Add a stderr warning in the default-profile
  case at minimum.

### F-03 — Low — SSH identity key is resolved only after auto-create allocation

- **Where:** allocation happens at `internal/cli/ssh.go:242`
  (`resolveSSHTarget` → `autoCreateSSHSession`, `ssh.go:104-122` →
  `createSession`), but key discovery happens later inside
  `sshx.Runner.Run` (`internal/sshx/runner.go:38`
  `ResolveKeyWithWriter`). The fingerprint *format* is validated before
  allocation (`ssh.go:226-232`) — the key *file* is not.
- **Attack scenario:** `golab ssh --identity ~/.ssh/missing_key` (or a
  passphrase-protected default key with no TTY/agent) on a host with no
  sessions allocates a billable VM, then fails with exit 2. The session is
  persisted and keeps billing until stopped (only `--rm` tears it down,
  `runner.go:26-27`). Self-inflicted, but it breaks the "validate keys
  before any allocation" invariant and is the one spend path where a typo
  costs money before any other validation runs.
- **Impact:** bounded unexpected CU spend; discoverable via `golab sessions`.
- **Remediation direction:** resolve (and, in non-interactive mode,
  signer-check) the identity in `sshCommand` before `resolveSSHTarget`,
  or at minimum `os.Stat` an explicit `--identity` path there, mirroring
  `run`'s script pre-check.

### F-04 — Low — Loopback MCP HTTP: no cross-origin protection; plaintext token on non-loopback binds

- **Where:** `internal/mcpserver/mcpserver.go:285-290` constructs the SDK
  streamable-HTTP handler with only `Logger` and `SessionTimeout`;
  `:395-404` serves plain HTTP (`ListenAndServe`, no TLS).
- **Evidence:** in pinned SDK v1.9.1 (`mcp/streamable.go`), DNS-rebinding
  protection is on by default (`DisableLocalhostProtection` unset — the
  Doc comment at `streamable.go:191-199` describes rejection of non-loopback
  `Host` headers for loopback-delivered requests, implemented at `:363-372`),
  so classic rebinding is mitigated. But `CrossOriginProtection` is nil
  ("no cross-origin protection is applied"), and golab adds no `Origin`
  check of its own. Any local process can also call the loopback endpoint
  token-free (documented, warned at `mcpserver.go:392-394`).
- **Attack scenario:** (i) a malicious web page attempts simple-request
  POSTs to `127.0.0.1:8080/mcp` — response opacity (session-id unreadable
  cross-origin) and the Host check make a full browser-drive chain hard
  (*inferred* from SDK semantics, not live-tested); (ii) with
  `--allow-interfaces --auth-token` on a LAN address, the bearer token
  travels in cleartext HTTP, sniffable by a network-position attacker.
- **Impact:** (i) low; (ii) token disclosure → F-01 impact, network-local.
- **Remediation direction:** wrap the handler with
  `http.NewCrossOriginProtection()` (Go ≥1.25 stdlib; the SDK's own doc
  recommends this) or an explicit loopback-Origin allowlist; warn at
  startup when a non-loopback bind is served over plaintext HTTP.

### F-05 — Low — `bundle verify --env` allocates without the budget guard

- **Where:** `internal/cli/env.go:253-266` calls `createSession` directly;
  the other five allocation callers (`new`, `run`, `detach`, ssh
  auto-create ×2) all call `guardBudget` first. The fresh VM is always torn
  down afterwards (`env.go:268-285`), bounding the spend to minutes.
- **Impact:** a configured CU reserve floor does not restrain this explicit,
  confirm-gated command. Low.
- **Remediation direction:** call `guardBudget` before `createSession` in
  `verifyBundleEnv`, for symmetry with every other spend path.

### F-06 — Low — Windows owner-only file privacy is a no-op (known, documented)

- **Where:** `internal/platform/platform.go:135-142` — `MakePrivate`
  returns `nil` on Windows; `MkdirAll(…, 0o700)` modes are likewise ignored
  there (`atomicwrite.go:16-18` acknowledges this). Token file, state files,
  history and `known_hosts.json` on Windows rely entirely on the
  `%APPDATA%` profile ACL.
- **Impact:** on any Windows host whose profile directory ACL is looser
  than expected (shared workstation, redirected profile), the 0600
  invariant silently does not hold. Already tracked since AUDIT-02 S-12 /
  AUDIT-03 §1.3.3; still not implemented. **Remediation:** explicit
  owner-only DACL via `golang.org/x/sys/windows` in a
  `platform_windows.go`, plus a CI DACL assertion.

### F-07 — Low — Installer/update hardening inconsistencies

Three small items, all defence-in-depth behind the signature gate
(none lets unsigned code in):

1. **Initial update URL host not allowlisted** —
   `internal/update/http.go:88-109` allowlists *redirect* targets, but
   `getBytes` (`:143-159`) never checks the initial URL. Asset/signature/
   SBOM URLs come from the GitHub API JSON (`check.go:162-169`); a hostile
   or spoofed metadata response could send the (credential-free) fetch to
   an arbitrary HTTPS host. Impact is privacy/DoS only: the artifact digest
   is bound by the pinned-identity signature (`verify.go:183-186`).
   *Fix:* apply `allowedUpdateHost` to the initial request URL too.
2. **install.sh tar path does not reject link members** —
   `install.sh:494-507` validates member *names* then runs
   `tar -xzf … golab` / `… golab-skills.tar.gz` and (for skills)
   `tar -xzf "$bundle" -C "$skills_dir" golab-operations colab-mcp`
   (`:530-531`) without the symlink/type rejection the python fallback
   performs (`install.sh:244-245`). A crafted skills bundle (only reachable
   inside a signed release) could plant a symlink and write through it.
   *Fix:* list member types (`tar -tv`) or extract via the python path in a
   scratch dir and copy verified regular files. By contrast
   `install.ps1`'s `Expand-TarGz` (`install.ps1:217-246`) does reject links
   and traversal, but allocates `New-Object byte[] ([int]$size)` from the
   untrusted header (`:237`) — a hostile member size is a local OOM. Cap
   member/total size there.
3. **install.ps1 redirect downgrade** — `Save-Url` (`install.ps1:65-72`)
   checks only the initial URI is `https://`; `Invoke-WebRequest` may follow
   a redirect to plaintext. Integrity still rests on checksum+cosign, so
   this is a transport-hygiene gap vs install.sh's `--proto-redir =https`
   (`install.sh:84`). *Fix:* `-MaximumRedirection 0` + manual redirect loop
   with scheme checks, as in recent PowerShell versions.

**Update replace window (Info→Low, folded here):** `replaceBinary`
(`internal/update/install.go:250-300`) renames target→`.old` then
tmp→target with only post-hoc best-effort dir sync (`:297-299,306-313`),
and `CleanupOld` (`:318-324`, called unconditionally at startup,
`internal/app/app.go:109-114`) deletes `.old` without checking the target
exists. A crash between the two renames leaves the only copy at `.old`,
which the next launch deletes. Practically unrecoverable-by-launch (the
binary is gone), so availability-only; recommend `CleanupOld` refuse to
delete when the target is missing.

### F-08 — Info — Plain-string credential copies outside the `Secret` type

`internal/runtime/rest.go:26,56-62` stores the proxy token as a plain
`string` field for the client's lifetime (used only in `headers()`,
`:67-76`; errors go through `safeError`). `whoami`'s bearer capture
(`cli/utility_extra.go:60-72`) and tokeninfo helpers
(`cli/utility_extra.go:139-155`, `cli/account.go:107-113`) similarly carry
the access token as `string`. No logging path was found for any of them,
and Go panic traces do not print locals, so residual risk is a future
`%#v`/debug-print accident. *Fix:* hold `logx.Secret` in `restClient` and
reveal at header-build time, matching the codebase's own pattern.

### F-09 — Low — VM-side persistence of injected secrets and detached payloads

- **Where:** (i) user cells run with the default `store_history=true`
  (`internal/runtime/kernel.go:146-150`; `api.go:81-89`), and the code sent
  includes the secret prelude with literal values
  (`cli/execution.go:447` `prelude + block.code`, executed at `:487-492`;
  same shape in `run.go:544,602`). Internal helper cells explicitly disable
  history (`execution.go:49`, `run.go:503`, `detach.go:131`), user cells do
  not. (ii) Detached runs write `payload.b64` containing the env map and
  script to `/content/.golab/runs/<id>/` (`detach/detach.go:135-167,262-281`);
  no deletion path was found in `internal/cli`, `internal/detach` or
  `internal/contents`.
- **Context:** local history/notebooks/JSON are correctly redacted first
  (`execution.go:543`, `run.go:586,646`; `cli/secrets.go:336-415`), and the
  secret is in the VM's environment by design — so this is persistence
  *inside the user's own ephemeral VM* (kernel `%history`, payload file),
  readable by any later code/process on that VM until teardown.
- **Remediation direction:** when any `--secret`/`--env-file` value is
  present, either send the prelude as its own `StoreHistoryDisabled` cell
  or set `StoreHistoryDisabled` for the user cell; delete (or never write)
  detached payload env after runner start, and document that `--env`
  values persist on the VM for the run's lifetime.

### F-10 — Info — Library-level host override accepted by `colabapi.New`

`parseBase` (`internal/colabapi/client.go:144-156`) accepts any absolute
`http(s)` base, including plaintext non-loopback. The shipped CLI never
exposes this (app defaults are pinned, `app/app.go:53-56`), so release
builds are unaffected — this is an `internal/` API footgun only, and the
fakes depend on it. Noted for completeness against invariant 2's wording.

### F-11 — Info — Two one-shot GETs bypass the tuned-transport helper

`cli/utility_extra.go:155` (whoami tokeninfo) and `cli/account.go:113`
(tokeninfo email) use `http.DefaultTransport` with only a client-level
10 s timeout. `DefaultTransport` carries dial/TLS timeouts but no
response-header timeout; the client `Timeout` still bounds the whole call.
Invariant wording ("explicit connect/TLS/header/idle timeouts" everywhere)
is technically unmet at these two sites. *Fix:* reuse
`auth.newBaseTransport()`-equivalent via a shared helper.

### F-12 — Low — History export does not re-redact stored payloads

`internal/history/export.go:50-138` renders stored events verbatim.
Redaction happens at append time (`history/event.go:163-199`,
`history/logger.go:78`), so legacy Python-written or hand-edited history
files export exactly what they contain (code, outputs, token-shaped
strings). Related: `resume` (`cli/resume.go:102`) logs outputs through the
history layer's regex/key redaction but cannot apply the original run's
`execRedactor` (different process; a non-token-shaped secret echoed by the
resumed cell would persist). *Fix:* run stored payloads through
`redactJSONValue` at export/read time as defence in depth.

Also noted (Info): `trace --unsafe-bodies` redaction
(`internal/trace/trace.go:308-346`) keys on substrings (`token`, `secret`,
…) but not bare `code`/`auth_code`; non-JSON bodies are excluded entirely,
and the token exchange is form-encoded, so the practical exposure is a
JSON body carrying an OAuth `code` field. The mode is labelled UNSAFE per
event (`:244`) — acceptable residual, widen the list anyway.

## 5. Verified solid (checked, no finding)

- **Redaction core**: `Secret` defeats `%v/%+v/%#v/%q`/slog
  (`logx.go:31-46`, regression tests `logx/wave1_test.go`); `Redact` covers
  bearer, JSON fields, query params and the Colab token headers
  (`logx.go:154-170`); history/agentout/bundle share the canonical table
  (`history/event.go:189`, `agentout/agentout.go:232,262`,
  `bundle/bundle.go:44-70` with segment-wise secret-key rejection) — the
  divergent-copy problem from AUDIT-05 is fixed.
- **OAuth pinning**: planted stored `token_uri`/`client_id` ignored and
  pinned endpoint still refreshes (tests run this audit, §1); token
  responses' bodies never enter errors (`auth/oauth2.go:485-527`); PKCE
  S256 + random state (`:437-450`); refresh rotation persisted
  (`:399-411`); only refresh token + metadata persisted (`:568-591`).
  `state` is generated but unverifiable in the manual copy-paste flow —
  acceptable, PKCE verifier is the binding control (Info, upstream parity).
- **whoami/tokeninfo**: bearer in header only, query param stripped,
  bodies never echoed (`cli/utility_extra.go:134-200`;
  `cli/account.go:103-125`).
- **State & token files**: symlink/TOCTOU refusal, 0600 self-heal, `.bak`
  refresh (`state/state.go:313-418`); token fallback file via
  `WriteFileAtomic` 0600 + post-chmod (`auth/tokenstore.go:245-304`);
  keyring probe timeouts (`:46-77`); macOS keyring Set passes the secret
  on stdin, not argv (verified in pinned go-keyring v0.2.8). Zero wire/
  golden fixtures are fabricated (`testdata/` READMEs only).
- **Injection**: every VM-code generation site audited — `pyRepr`
  JSON-literal quoting (incl. HTML-escape-off encoder,
  `cli/helpers.go:66-74`), `json.loads` payloads, vmstat payload decode +
  `shlex.quote` pipelines (`vmstat.go:180,215`), detach base64 payload
  (`detach.go:264-280`), drivemount `pyRepr` (`automation.go:542-543`),
  run argv `pyRepr` (`run.go:64-75`). `ssh -- CMD` single-arg shell-line
  semantics match OpenSSH by design (`sshx/command.go:27-39`); forbidden
  `--secret` names can never reach the keyring fallback (`secrets.go:209-229`).
- **Spend paths**: all `createSession` callers validate name/accelerator/
  script/notebook/envfile/lockfile/TTL before `Assign` (`session.go:111`);
  enforced-budget unknown-usage fails closed once a profile loads
  (`budget.go:75-83`, `cli/budget.go:178-183`); `--explain` performs no
  allocation on every path checked.
- **Update chain**: pinned owner/repo (`app/app.go:121-128,343-358`),
  throttled check, exact-stem bundle selection (`check.go:249-276`),
  checksum constant-time compare (`verify.go:56-70`), mandatory
  signature+SBOM (`install.go:55-78`), SAN regex anchored at
  `@refs/tags/v` with the reasoning recorded (`verify.go:169-177`),
  redirect policy (`http.go:88-109`), bounded downloads/extraction
  (`http.go:27-30`, `install.go:126,148-175`), flat allowlist
  (`install.go:196-223`). Release workflow: privilege-split jobs,
  SHA-pinned actions, annotated-tag requirement, v0.3 bundle-format guard
  (`release.yml:8-23,38-40,134-151,180-201`). The user-editable
  `update_url` setting is inert display state (`state/state.go:103-116`);
  the updater never fetches it.
- **SSH**: TOFU pinning with fail-closed mismatch, explicit
  `--accept-host-key` decorator that can only narrow trust
  (`sshx/hostkey.go:99-163`, `config.go:92-105`), fingerprint-only errors,
  locked 0600 pin store (`hostkey.go:203-310`); nil callback refused
  (`session.go:20-25`); RSA refused (`keys.go:31-52`); loose key perms
  warned (`keys.go:240-246`); WS token URL errors redacted
  (`sshx/wire.go:82-127`). External-OpenSSH `accept-new` path is
  docs-only (CHANGELOG:228) — no generated config was found in code, so
  the embedded TOFU store is the only operative policy.
- **MCP**: wildcard bind refused without flag+token and any non-loopback
  bind refused without token (`mcpserver.go:386-394`); constant-time
  bearer compare (`:320-328`); confirm gating present on every mutating
  tool (`tools.go:427-433` and per-tool annotations) — with the caveat in
  §6 that `confirm:true` is friction, not authorisation, since the client
  supplies it. Subprocess argv carries secret *names* only
  (`tools.go:710,741`); code travels on stdin (`tools.go:693`).
- **Terminal escapes**: state-machine sanitiser drops OSC/DCS/APC/PM,
  non-SGR CSI and C1 forms, preserves only bounded SGR
  (`render/sanitize.go:46-304`); no production path sets `Raw: true`.
- **Supply chain in CI**: actions SHA-pinned, govulncheck version-pinned,
  `contents: read` default (`ci.yml:5-14,90-92`); Docker build context
  excludes `.env`/artefacts (`.dockerignore`). Residual Low: base images
  are tag- not digest-pinned (`Dockerfile:11,26,34`).
- **go.mod hygiene**: `CGO_ENABLED=0` in the Dockerfile build
  (`Dockerfile:20`); no `GOOS=android` anywhere found.

## 6. Threat-model gaps the invariant list misses

1. **`confirm:true` is not an authorisation boundary.** A prompt-injected
   agent can supply it itself. Anything the MCP server process can read
   from its environment via `--secret NAME` (`cli/secrets.go:218-228`
   reads process env first) can be bridged into a VM and read back by the
   agent. Operators should treat a running MCP server's environment as
   agent-readable; consider a server-side allowlist for secret names.
   (Design disclosure, Info.)
2. **Sessions file is a credential store.** `sessions.json` carries live
   proxy tokens alongside their URLs; any tool that prints session URLs
   repeatedly widens exposure. 0600 + tamper-refusal mitigate; treat the
   whole config dir as secret-equivalent in backups/sync.
3. **Environment-variable trust.** `COLAB_CONFIG_DIR`,
   `COLAB_SESSIONS_FILE`, `GOLAB_BUDGET_FILE`, `SSL_CERT_FILE` (Termux
   shim, `platform.go:157-165`) and `http.ProxyFromEnvironment` (every
   transport) mean whoever controls the process environment controls
   CA trust, proxying and state location. Standard for CLIs, but worth
   stating: env control ⇒ game over, and no release-build guard exists
   for these (only the `COLAB_TEST_*` family is test-gated).
4. **MCP subprocess inherits the full server environment**
   (`mcpserver/runner.go:97`), including `GOLAB_MCP_AUTH_TOKEN` and any
   secret-source variables. Harmless for the same-binary child today;
   brittle if tools ever spawn third-party binaries.

## 7. Residual human-only verification

Unchanged from AGENTS.md "Human-only" and not discharged by this audit:

- Live OAuth consent (incl. scope-mode-change re-consent) and Drive mount.
- Interactive-TTY `repl`/`ssh` and passphrase prompts on real terminals.
- Signed-release proof: an actual tagged release verified end-to-end by
  `golab update --install` / `install.sh` / `install.ps1` on a clean host
  (the verifier evidence above is static; the `release.yml`
  filename pin must be re-proven against Fulcio on the next tag).
- Windows DACL behaviour (F-06) and running-`.exe` self-update on a real
  Windows machine; Termux DNS/CA shim on a real device.
- Live billable probes of any kind (incl. budget `ccu-info` accuracy).

## 8. Prior-audit cross-reference

AUDIT-02 S-4/S-7/S-8, AUDIT-05 items 1–7 (redaction divergence, `Secret`
`%#v` bypass, whoami query token, repl history) verified **fixed** at this
HEAD with current file:line evidence above. AUDIT-03 §1.3.3 / AUDIT-02 S-12
(Windows ACL) remains open as F-06. The AUDIT-02 panic-canary suggestion
(`docs/AUDIT-02-protocol-security.md:175`) is still unimplemented — see
F-08. No prior Critical/High item was found regressed.
