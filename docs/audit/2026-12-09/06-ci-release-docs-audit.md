# Workstream 6 — CI / release / packaging / docs-drift audit (2026-12-09)

> HEAD `3d9b024`. Read-only audit; only this report was written. Evidence labels:
> **verified** = observed in code, a named command run, or a fetched primary
> source; **inferred** = reasoned from code/docs without execution. External
> facts were checked against GitHub release APIs / upstream source fetched
> 2026-12-09 (URLs in §2). `goreleaser check` was **not** run: the binary is
> absent on this host (§2.4). No snapshot release was run into `dist/`.

## 1. Workflows — verdicts

All 35 `uses:` references in `.github/workflows/*.yml` are pinned to full
40-hex commit SHAs (**verified** by script; zero unpinned). Latest sampled CI
health (GitHub API, **verified**): last 30 `ci` runs ≈13 failures, all during
2026-12-08 evening WIP pushes to `main`; job-level samples show real gate
failures (lint; one-OS test), not infra flakes; wall time ≈13–16 min. The two
runs touching HEAD-era commits succeeded.

| Workflow | Trigger | Permissions | Concurrency / timeout | Verdict |
|---|---|---|---|---|
| `ci.yml` | push `main`, all PRs (no path filters) | top `contents: read` only ✓ | **none** — no `timeout-minutes`, no cancel | Sound gates; add timeouts + PR cancel (F-05) |
| `docker.yml` | push `main` + `v*` tags | job: `contents: read`, `packages: write`; no `id-token` ✓ | group `docker-<ref>`, no cancel; **no timeout** | Good; verify-stage smoke before push, digest smoke after ✓ |
| `docs.yml` | push `main`, dispatch | **top-level `pages: write` + `id-token: write`** ✗ | group `pages`, no cancel; **no timeout** | Over-privileged build job (F-03) |
| `live-e2e.yml` | dispatch only, `main` only, `vars.LIVE_E2E_ENABLED=='true'` | `contents: read` ✓ | group concurrency 1, 30 min ✓ | Honest kill-switch; notes below |
| `qemu-smoke.yml` | dispatch only (cron commented) | `contents: read` ✓ | cancel-in-progress; **no timeout** | Skeleton, labelled; dispatch bypasses var (F-06) |
| `release.yml` | push `v*` tags; both jobs also `if: startsWith(refs/tags/v)` | top `{}`; build `contents: read`; sign `contents: write` + `id-token: write` ✓✓ | group `release-<ref>`, no cancel; **no timeout** | Exemplary split; see §2 |
| `termux-nightly.yml` | dispatch only (cron commented) | `contents: read` ✓ | cancel; 45 min ✓ | Can never go green; dispatch contradiction (F-06) |

Per-workflow notes:

- **ci.yml** — 6-OS matrix (`windows-11-arm` drops `-race` via `TEST_FLAGS`
  with `shell: bash`, correct); SHA-pinned actions with version comments;
  govulncheck pinned `v1.9.0` via env (never `@latest`) ✓; `go mod verify`,
  redaction/paths scripts ✓; pwsh parse smoke for `install.ps1` gated to
  `ubuntu-latest` ✓ (this is what caught the `${asset}` quoting bug, commit
  `27ef724`). Weaknesses: no per-job timeouts (GitHub default 360 min);
  superseded PR runs are not cancelled; `quality-gates` re-runs the whole
  suite under coverage after the race matrix (duration, inferred acceptable);
  the comment "nightly workflow runs the long gate" (ci.yml:117) is **stale**
  — no nightly workflow exists (F-07).
- **docker.yml** — pushes only on `main`/`v*` (no PR exposure); BuildKit
  provenance `mode=max` + SBOM on the pushed image; deliberately no
  `id-token: write` (comment explains BuildKit vs GitHub-nativeDifference —
  **inferred** acceptable). The verify target (both binaries' `--help` + both
  `SKILL.md`) gates the push ✓. Note the image is built from source, not
  promoted from the signed release artefact — a deliberate parallel channel,
  divergence from "promote the same artefact" recorded as F-11 (info).
- **docs.yml** — `docs-site/requirements.txt` pins exact versions ✓
  (Markdown/PyYAML/Pygments), but the `build` job also holds
  `pages: write` + `id-token: write` from the top-level block while running
  `pip install` (third-party setup code): scope those two permissions to the
  `deploy` job only (F-03).
- **live-e2e.yml** — kill-switch is real: unset `LIVE_E2E_ENABLED` ⇒ job
  skipped ✓; billable allocation additionally requires
  `inputs.allow_allocations` **and** the exact string
  `I ACKNOWLEDGE BILLING` (guard step) **and** the step-level `if` ✓;
  sweeper `APPLY=1` only under the same opt-in ✓; final emptiness check greps
  the exact stderr string the CLI emits (`internal/cli/session.go:365`,
  verified). Residuals (F-08, low): `COLAB_REFRESH_TOKEN` is job-level env
  (present during `make build`); if `exec` fails, `stop` in the same step
  never runs and the 60-minute-age sweeper cannot reap the fresh leak — the
  final check then fails loudly for a human, which the comments state.
- **qemu-smoke.yml** — header honestly calls itself a skeleton. But
  `if: vars.QEMU_SMOKE_ENABLED == 'true' || event == workflow_dispatch`
  means manual dispatch always runs regardless of the variable; since the
  cron trigger is commented out, the variable currently gates nothing.
- **termux-nightly.yml** — worse: the same `|| workflow_dispatch` job `if`
  admits dispatch, then the guard step *exits 1* unless the variable is
  `true`, and the final "Shim tests (TODO)" step exits 1 unconditionally —
  the job can never pass, and dispatch queues on a `[self-hosted, linux, kvm]`
  runner that may not exist. Labelled skeleton, but the dispatch semantics
  contradict qemu-smoke (F-06).
- **release.yml** — see §2. No `timeout-minutes` on either job (F-05).

No plaintext secrets anywhere: only `secrets.GITHUB_TOKEN` (scoped per job)
and `secrets.COLAB_REFRESH_TOKEN` (live-e2e) are referenced (**verified**).

## 2. Release chain — producer ↔ verifier consistency

### 2.1 Consistency table

| Contract | Producer | Verifier | Match? |
|---|---|---|---|
| Archive name | `.goreleaser.yaml:78` `golab_{{ .Version }}_{{ .Os }}_{{ .Arch }}.tar.gz` for all targets; `format_overrides` adds `.zip` for Windows only | `internal/app/app.go:339-341` `^golab_v?\d+\.\d+\.\d+.*_<os>_<arch>\.tar\.gz$`; `check.go` excludes bundle assets | ✓ (zip never selected by updater; signed for winget) |
| Asset count | 13 tar.gz (20 combos − 7 ignores) + 3 zip + `checksums.txt` + 32 sidecars = **49** | `release.yml` asserts ≥13 tarballs, exactly 3 zips, and one asset per class | ✓ recomputed; live v0.6.0 has exactly 49 assets (API, §2.2) |
| `checksums.txt` | `name_template: checksums.txt`, sha256; 16 lines incl. zips | `isChecksumAsset`; `fetchChecksum` strips GNU `*` marker (`check.go:207-211,304-315`) | ✓ |
| Signature bundle | sign job: `cosign sign-blob --new-bundle-format` → `<archive>.sigstore.json` | `isSignatureAsset` ("sigstore", not "sbom"); `selectPlatformBundles` exact-stem match, no global-first fallback (`check.go:249-276`); sigstore-go v0.3 parser, SCT required (`verify.go:153-163`) | ✓ |
| SBOM bundle | `cosign attest-blob --new-bundle-format --type https://cyclonedx.org/schema/bom-1.5` → `<archive>.sbom.sigstore.json` | `isSBOMPredicateType` accepts `…/schema/bom` / `…/schema/bom-*` (`sbom.go:18-29`); subject digest bound via `verifyBundle` | ✓ — exact URI, not the `cyclonedx` alias that broke v0.1.7 |
| Identity SAN | sign job mints certs as `https://github.com/20Youssef10/golab/.github/workflows/release.yml@refs/tags/v…` (job in same workflow file) | `verify.go:175-177` regex `^https://github\.com/<Owner>/<Repo>/\.github/workflows/release\.yml@refs/tags/v`, issuer pinned; app defaults `Owner=20Youssef10`, `Repo=golab` (`app.go:121-128`); proof step asserts `GITHUB_REPOSITORY` equals the pin | ✓ `TestPinnedWorkflowIdentityMatchesGolabRepo` **passes** (run this audit) |
| Bundle format | cosign **v2.6.5** (env pin, `release.yml:138`) + `--new-bundle-format` on both commands; upstream source confirms the `NewBundleFormat` → `MakeNewBundle` branch (fetched `attest_blob.go`, v2.6.5 tag) | sigstore-go `bundle.UnmarshalJSON` — v0.3 protobuf only; legacy `base64Signature` bundles hard-fail (the v0.1.6 incident) | ✓ guarded by `jq` `.mediaType contains "v0.3"` + inclusionProof checks (guard behaviour spot-probed with local `jq`: missing/non-string mediaType exits 4) |
| SBOM predicate guard | DSSE at bundle **root** (cosign writes `mediaType/verificationMaterial/dsseEnvelope`) | proof guard reads `(.dsseEnvelope.payload // .content.dsseEnvelope.payload)` — the two-path fix from the v0.1.8 failure | ✓ live bundle confirmed root-layout (§2.2) |
| SBOM producer | syft **v1.57.2** (pinned via `download-syft`, SHA-pinned action) scanning `.` → `dist/sbom.cdx.json`; same SBOM attested per artefact | verifier checks predicate *type* + subject digest only, not SBOM contents | ✓ (contents never re-verified by design) |
| GoReleaser pin | `GORELEASER_VERSION: v2.20.3` in all three action steps; action itself SHA-pinned | — | ✓ exists: published 2026-11-20 (GitHub API **verified**) |
| Annotated tag | build job fetches tag and asserts `git cat-file -t == tag` | SAN requires `refs/tags/v` | ✓ (v0.6.0 tag is annotated, verified locally) |
| Publish path | build: `goreleaser release --clean --skip=publish` (`contents: read` only, token backstopped by permissions); sign: `gh release create --verify-tag` + `gh release upload dist/*.sigstore.json`, **no `--clobber`** | updater rejects missing/invalid bundle classes fail-closed (`ErrMissingSignature`/`ErrMissingSBOM`) | ✓ — but `docs/RELEASING.md` still describes goreleaser publishing (F-01) |
| Privilege split | `build` runs goreleaser+syft with **no** `id-token: write`, **no** `contents: write`; hands `dist/` over as a 1-day Actions artefact; `sign` (only `id-token: write` holder) has **no checkout and executes no build code** | SAN unchanged because both jobs live in `release.yml` | ✓ exemplary; the v0.1.6–v0.1.8 lesson (cosign-green ≠ installable) is now encoded as three `jq` guards, not just cosign exit codes |

### 2.2 Live verification of the published v0.6.0 release (read-only GETs)

- GitHub API: release `v0.6.0` published 2026-12-08T23:24:06Z, **49 assets**,
  exact expected naming (13 tar.gz + 3 zip + checksums + 32 sidecars).
- Workflow run `48183352182` on `v0.6.0`: **success** — the build/sign split
  has now run green live once (**verified** via API).
- Fetched `golab_0.6.0_linux_amd64.tar.gz.sigstore.json`: `mediaType …v0.3+json`,
  tlog `inclusionProof` present, no legacy fields.
- Fetched `….tar.gz.sbom.sigstore.json` (2.5 MB): v0.3, root `dsseEnvelope`,
  decoded DSSE `predicateType == https://cyclonedx.org/schema/bom-1.5` ✓.
- `checksums.txt`: 16 lines, contains the linux_amd64 line ✓.
- Full cryptographic verification was **not** re-run (cosign absent locally);
  format-level producer/verifier agreement is **verified**, end-to-end
  `golab update --install` against v0.6.0 is **not recorded anywhere in the
  docs** (search found no v0.6.0 install proof) — RELEASING §6.3's
  non-waivable human test has no recorded evidence for this tag (F-02, info).

### 2.3 External pin verification

- goreleaser **v2.20.3**, syft **v1.57.2** (2026-11-16), golangci-lint
  **v2.15.0** (2026-10-16), cosign **v2.6.5**: all exist (GitHub API, verified).
- Every cosign bootstrap digest pinned in `install.sh:43-61` and
  `install.ps1:55-58` (incl. `cosign_checksums.txt` SHA-256 `4037b3c8…`)
  matches the upstream v2.6.5 release assets exactly (**verified** via API
  digests for all 5 shell assets + windows exe + checksums file).

### 2.4 `goreleaser check` feasibility

**Not runnable here**: `goreleaser`, `cosign`, `syft`, `golangci-lint`,
`docker` and `pwsh` are all absent on this host (recorded, per instructions
no snapshot release was attempted). Compensating checks run: all workflow +
goreleaser + golangci YAML parses under PyYAML; asset-count arithmetic
recomputed; live release inspected instead. CI runs `goreleaser check` +
snapshot on every tag before the real build (**verified** in `release.yml:67-87`).

### 2.5 Residual mismatch risks

- **F-01 (Medium, docs):** `docs/RELEASING.md:64-72` still says the pipeline
  "runs `goreleaser release --clean` to publish archives + checksums.txt" —
  the current split publishes via `gh` in the sign job. The `.goreleaser.yaml`
  `release:` section (owner/name/`name_template`/`prerelease: auto`) is now
  dead config under `--skip=publish`; the sign job reimplements prerelease
  detection by regex. In the highest-stakes runbook, this invites operator
  error on the next tag.
- Sign-job tarball assertion is `>= 13`, not `== 13` (matrix shrink would
  pass silently). Low.
- Post-release proof verifies the *local* `dist/` bytes plus remote asset
  *names*; it does not re-download remote bytes. Safe direction (upload is
  the same bytes), noted for completeness. Low/info.
- Partial-failure mode: if bundle upload fails after `gh release create`,
  re-running the tag fails at `create` (release exists) — by design
  (immutability), recovery is a new patch tag, as RELEASING §7 states.

## 3. Makefile reality vs AGENTS.md

**Verified** against the file (68 lines): `check = vet + test (-race) + lint +
redaction + paths` exactly as AGENTS.md states; `all = check + build`;
`test` uses `-race -count=1` (CI overrides flags only for windows-11-arm);
`cross` writes `./dist` (P0-4 fixed) and covers the full `go tool dist list`
for linux/darwin/windows/freebsd — broader than the 13-artefact Tier-1 matrix
(includes mips/loong64/ppc64/s390x…), then `cross-smoke` magic-checks every
artefact and executes the host binary — but host-exec is **WARN-and-skip** if
the host binary is missing (`scripts/cross-smoke.sh`), so that gate can pass
having executed nothing on an unusual `GOOS` (low). `coverage` →
`dist/coverage.out`; `coverage-gate` reruns tests then
`scripts/coverage-gate.sh` (15 packages; CI floors the original five at 70 via
`vars.COVERAGE_MIN`, ratchets just below measured values — header and
CONFORMANCE §3 agree, **verified** by reading the script).
`fuzz` = 10 s × runtime `FuzzDecodeFrame` + render `FuzzSanitize` ✓, but a
third fuzz target exists (`internal/repl/sanitize_test.go:FuzzSanitize`) and
is in **neither** `make fuzz` nor CI (F-07). `golden` builds then runs all 8
scenarios ✓ (8 fixture dirs present, verified; `testdata/wire/` still
README-only, verified). `goleak-check` checks wiring strings only — execution
happens in the race suite (script header states this honestly). No target
writes outside the workspace except `scripts/make-skills-archive.sh`'s fixed
`/tmp/golab-skills.tar.gz` (see F-09). `make check` was not run (audit
constraint); three targeted single-package tests were run (§9).

## 4. Installers, packaging, Docker, Termux

**install.sh / install.ps1 — strong (verified).** Both: HTTPS-only downloads
(curl `--proto =https`, wget `--https-only`, python redirect guard /
PowerShell TLS 1.2 floor); SHA-256 gate against `checksums.txt` *before*
cosign; cosign floor **v2.6.5** enforced before verification with actionable
errors; missing/old cosign bootstrapped from the pinned sigstore release
after verifying `cosign_checksums.txt` against its pinned digest *and* the
binary against its pinned per-platform digest (all digests match upstream,
§2.3); identity regex pins
`^https://github\.com/20Youssef10/golab/\.github/workflows/release\.yml@refs/tags/v`
plus the OIDC issuer — exactly the verifier's SAN. Extraction is
allowlist-only (flat archive members enumerated pre-extract; skills bundle
traversal/link-checked in both tar and python fallback paths; PS uses a
`.NET` GZipStream reader with USTAR-prefix handling and drive/traversal
rejection). PS digest bug (`TrimStart` eating leading hex) is fixed with the
exact `'^sha256:'` strip and regression-tested in CI (`ci.yml:40-50`); the
`${asset}:` quoting fix (commit `27ef724`, `$asset:` parsed as scoped
reference) is present at `install.ps1:98,104` and no other bare `$var:`
string interpolations remain (remaining hits are `$env:`/`$script:`, valid).
Platform gaps are fail-closed, not insecure: install.sh maps no `riscv64` or
`freebsd` (assets exist; `golab update` covers them) and its cosign bootstrap
covers amd64/arm64/arm only — a 386 host without a local cosign ≥2.6.5 gets an
actionable hard error. Low (F-10).

**Dockerfile (verified).** Multi-stage: `golang:1.27.4-alpine` builder →
`verify` stage (alpine, runs `--help`/`mcp --help`, asserts both skills) →
`gcr.io/distroless/static-debian12:nonroot` runtime, `USER nonroot`,
`ENTRYPOINT ["/golab"]`, skills at `/usr/share/golab/skills`. Distroless
claim is accurate. Weakness: all three base images are **tag-pinned, not
digest-pinned**, and `:nonroot` floats (F-09). `.dockerignore` correctly
keeps `.agents/skills` in context. Docker absent locally, so the verify
target was not executed here (CI runs it).

**packaging/ (verified).** Values are **current, not stale**: all 10 pinned
hashes (brew ×4, scoop ×3 tar.gz, winget ×3 zip) match the published v0.6.0
`checksums.txt` fixture (`publishedV060` in
`internal/update/install_scripts_test.go:57-73`, itself transcribed from the
live release) — cross-checked programmatically this audit. Winget is
single-binary (`NestedInstallerFiles: golab.exe` only), matching the
goreleaser single-binary decision; `PackageVersion` is 0.6.0 in all three
winget files, brew, scoop and nfpm. What *is* stale is the prose:
every file's comments still instruct bumping "0.5.0" (installer BLOCKER
paragraph and checklist, `golab.yaml`, `golab.json` `_comment`, `golab.rb`
header, `nfpm.yaml` "same annotated v0.5.0 tag"), and
`scripts/update-packaging.py` rewrites versions/URLs/hashes but **not**
comments — so the next bumper's instructions point at strings that no longer
exist (F-04). `winget validate` was not available here (manifests admit
this); brew `ruby -c` passes; nfpm/scoop/winget channels remain live-unproven
by their own comments. Scoop uses `.tar.gz` URLs (inferred OK, unverified).

**docs/INSTALL-TERMUX.md — largely accurate (verified spot-checks).**
Identity string, predicate URI, and the `doctor --live` double gate
(`GOLAB_LIVE_PROBES=1` + `LIVE_E2E_ENABLED!=false`, enforced at
`internal/doctor/doctor.go:81`) are correct; the §3.1 caveat that
`sha256sum -c checksums.txt` needs all 16 assets downloaded is honest. One
omission: §4's archive inventory omits the flat `golab-skills.tar.gz` member
(present since v0.3.0, `.goreleaser.yaml:88-89`). Manual `cosign` steps are
optional-but-recommended with the ≥2.6.5 floor stated.

## 5. Lint / supply-chain configuration

`.golangci.yml` is **v2-formatted and schema-valid (verified)**: the v2.15.0
upstream JSON schema (fetched) defines top-level `formatters`/`exclusions`
and `gosecSettings.excludes`; the repo config uses exactly those keys
(`version: "2"`, `linters.enable`, `settings.gosec.excludes` G101/G115/G118/
G204/G304/G703 with a re-verification note, `exclusions.rules`,
`formatters: [gofmt, goimports]`). CI pins the linter action by SHA and
`version: v2.15.0` ✓; local `make lint` is unpinned by necessity (developer
tool). QEMU/Termux smoke configs: covered in §1 — honest skeletons, flawed
dispatch semantics (F-06). `scripts/check-redaction.sh` (scans all file
types, TLS/bearer literals) and `scripts/check-paths.sh` are wired into both
`make check` and CI's security job ✓. `scripts/live-sweeper.sh` is dry-run
unless `APPLY=1`, drives `sessions --json` + `reap --yes`, fail-safe on parse
errors ✓ (read, not executed).

## 6. Docs-vs-code drift (user-facing sweep)

Method: command inventory from `internal/cli/register.go` + every
`Use:` string (73 first-tokens incl. subcommands; `readme`/`skill` register
via helper at `utility_extra.go:294-296`), tool inventory from
`internal/mcpserver` registrations (46 `Name:` entries) cross-checked with
`docs-site/_data/mcp-tools.yml` (46 items), version from
`internal/version/version.go:7` (`Number = "0.6.0"`).

- **D-01 (Medium)** `docs/MIGRATION.md:67` and `:123` describe a *separate*
  `golab-mcp` binary, "42 tools", "shipped in every signed v0.5.0 release
  archive alongside `golab`", installable via `go install …/cmd/golab-mcp`.
  Code: single binary since v0.5.0's 49-asset decision (RELEASING §3,
  `.goreleaser.yaml:16-19`), 46 tools, no MCP artefact in the live v0.6.0
  asset list (verified). `cmd/golab-mcp` exists only as a shim.
- **D-02 (Medium)** Stale version examples: `docs/USAGE.md:408`,
  `docs/FAQ.md:19-20`, `docs/MIGRATION.md:15` all show `golab 0.5.0 …`;
  code reports `0.6.0`. The version guard test passes (first dated CHANGELOG
  section is `[0.6.0]`, run this audit) but does not scan these docs.
- **D-03 (Medium)** `docs/FAQ.md:177` claims **42 tools (20 read-only /
  22 confirm-gated)**; actual surface is 46 (22/24 per README/USAGE and the
  registration list). Root cause is structural: the single-source guard
  `TestToolCountSingleSource` (`internal/mcpserver/tool_count_test.go`)
  covers skills/docs-site/USAGE but **not** README.md, FAQ.md or
  MIGRATION.md — precisely where the stale claims live.
- **D-04 (Low)** `docs/USAGE.md:627-637` enumerates only **43 unique** tools:
  `colab_update`, `colab_install_mcp`, `colab_install_skills` are missing
  from both lists, and `colab_bundle_verify` is listed among read-only names
  (23 names) under a "22 read-only" claim (it is confirm-gated when
  `env: true`). The headline "46 … 22/24" is right; the lists are not.
- **D-05 (Low)** `CHANGELOG.md`: the `[Unreleased]` heading sits empty at
  line 645, between `[0.3.0]` and `[0.2.0]`, with no Unreleased section at
  the top — contrary to RELEASING §1.3's prescribed layout. The guard test
  only compares the *first dated* section to `Number`, so placement drift is
  undetectable by it. (Compare links at the foot are correct.)
- **D-06 (Low)** `docs/CONFORMANCE.md` staleness bundle: banner calls the
  v0.6.0 wave "unreleased" (line 12) though v0.6.0 published 2026-12-08
  (API-verified); test counts "664 functions / 103 files / 23 packages"
  (lines 40, 51-52) vs recomputed **1111 Test/Fuzz functions / 187 test
  files / 34 packages with tests**; §4's "a live tagged release is still
  required to prove the artifact hand-off" is superseded by run
  `48183352182` success. (Workstream 5 owns test-count detail; flagged here
  because §4 is release evidence.)
- **D-07 (Low)** `docs/MIGRATION.md:139` presents `init-gcp-project` as an
  upstream helper that `golab` does not provide; v0.6.0 golab has the
  command with confirm-gated `--apply` (`internal/cli/init_gcp.go`,
  USAGE:423). MIGRATION's extras list (line 66) also omits `account`,
  `attach`, `compat`, `env`, `jobs`/`logs`, and the README table (lines
  118-130) omits `account` and `init-gcp-project` rows (`init-gcp-project`
  appears only in prose, README:37). Completeness drift, not falsity.
- **D-08 (Low)** Packaging prose still keyed to v0.5.0 (see §4/F-04);
  `docs-site/_data/mcp-tools.yml:1` says "Generated … for v0.5.0 (46 tools)"
  — 46 is current, v0.5.0 had 42.
- **D-09 (Info)** `docs/COMPAT.md` is explicitly a v0.2.0 reconciliation
  (labelled, historical) and freezes upstream at `0abf82d v0.8.0+5`
  (COMPAT:3-6, MIGRATION:3) while code carries the unfalsifiable range
  `"0.8.x+HEAD"` (`version.go:14`, with an honest comment). Acceptable as
  dated snapshots; stale if read as current. `docs/FAQ.md:226` present-tense
  "are green" claims were not re-verified by this audit (sampled CI: latest
  runs green, burst period heavily red — §1).
- **Checked, no drift:** `--debug` is correctly described everywhere as
  nonexistent (`COLAB_DEBUG=1` only); every `--flag` claimed in
  README/USAGE/MIGRATION/FAQ resolves to a real flag definition (scripted
  cross-check; installer flags `--no-skills/--skills-dir` are the only
  non-CLI hits, correctly attributed); `ssh --force`, `url --open`
  (P0-1/P0-2), `sessions --web`, `exec --cell`, `upload -j` (default 4),
  `init-gcp-project` (USAGE/CHANGELOG/code), structured `--json` outputs and
  ExpireTime display all present in both code and USAGE.

## 7. AUDIT-INDEX P0 backlog — status at HEAD `3d9b024`

| ID | Status | Evidence |
|---|---|---|
| P0-1 `ssh --force` | **CLOSED** | Flag at `internal/cli/ssh.go:307-308`; stale-sshd kill tested (`ssh_test.go:350`); CHANGELOG:910 |
| P0-2 `url --open` no-op | **CLOSED** | `utility.go:59` flag, shared launcher `launchBrowserFunc` (310-312), upstream URL tests ported (`utility_test.go:10-11`) |
| P0-3 chunked upload truncation | **PARTLY CLOSED — live proof still open** | Code mitigations landed: typed `IncompleteUploadError` (`contents.go:55-90`), single-shot `chunk:1`, post-upload size verification GET (`verifyRemoteSize`, 522-542). But the code itself states the live >75 MiB SHA-256 probe "remains HUMAN REQUIRED" (518-519), a size-less server response stays optimistic (531-532), and CONFORMANCE §6.3 still lists it open. Do not mark fully closed. |
| P0-4 `make cross` session-local path | **CLOSED** | Writes `./dist` (`Makefile:33-41`); CI cross-build + smoke job green on sampled runs |
| P0-5 `CleanupOld` never called | **CLOSED** (code) | Called in `app.New` (`internal/app/app.go:112-114`); Windows device proof remains human-only per CONFORMANCE §6.7 |
| P0-6 release pipeline artefacts | **CLOSED** | `.goreleaser.yaml` + `release.yml` produce the exact 49-asset set; v0.1.9 and v0.6.0 runs green (API-verified); residual evergreen duty: per-tag non-waivable `update --install` proof (RELEASING §6.3), unrecorded for v0.6.0 |
| P0-7 Drive failure echoes raw HTML | **CLOSED** | `reportDriveFailure` never emits `StatusError.Body` (`automation.go:501-506`); `TestReportDriveFailureNeverEchoesRawHTML` (`automation_test.go:291`) |
| P0-8 module path / install identity | **CLOSED** | `module github.com/20Youssef10/golab` (`go.mod:1`); `go install …/cmd/golab@latest` documented (README:68); COMPAT:29-31 records the decision. Note `cmd/golab-mcp@latest` references in MIGRATION are the stale remnant (D-01), not the identity problem |

## 8. Skills duplication (`.agents/skills/` vs `internal/agentinstall/skills/`)

**Identical today (verified):** `diff -rq` clean; all 6 files byte-identical
(SHA-256 prefixes match pairwise); both trees validated with the
`agentskills` CLI this audit (`Valid skill` ×2). Drift *is* detectable:
`TestEmbeddedSkillsMatchRepo` (`agentinstall_test.go:549-571`, **passes** run
this audit) compares the embedded copy (`//go:embed skills`,
`agentinstall.go:109-110`) against the repo copy shipped in archives
(`scripts/make-skills-archive.sh` reads `.agents/skills`) and in the Docker
image (`Dockerfile:28,36`). Residual gap (low): the guard's file list is
hardcoded to the current 6 files — a *new* file added to one tree only
(e.g. a new `references/` page) would not be compared and could drift
undetected, also missing the release-archive/Docker copies which always read
the `.agents` tree. Recommend deriving the list by walking both trees.

## 9. Severity-tagged findings register

| ID | Sev | Finding | Location |
|---|---|---|---|
| F-01 | Medium | RELEASING runbook describes goreleaser publishing; actual publish is sign-job `gh` under `--skip=publish`; goreleaser `release:` block is dead config | `docs/RELEASING.md:64-72`, `.goreleaser.yaml:100-108`, `release.yml:87,218` |
| F-02 | Medium | User-facing docs drift: separate-binary/42-tool MIGRATION claims (D-01), stale 0.5.0 version examples (D-02), FAQ 42-tool claim (D-03); tool-count guard doesn't cover README/FAQ/MIGRATION | §6 |
| F-03 | Medium | `docs.yml` build job holds `id-token: write` + `pages: write` while pip-installing third-party code; scope to deploy job | `.github/workflows/docs.yml:12-15,28` |
| F-04 | Low | `update-packaging.py` doesn't rewrite comments; all packaging bump instructions still say "0.5.0"/"replace every 0.5.0" | `packaging/*`, `scripts/update-packaging.py` |
| F-05 | Low | No `timeout-minutes` on ci/docker/docs/release/qemu jobs; no PR concurrency-cancel in ci (360-min hung-job exposure, wasted minutes) | `.github/workflows/*.yml` |
| F-06 | Low | Disabled-by-default incoherence: qemu dispatch bypasses its kill-switch var; termux dispatch admitted by `if` then always failed by guard+TODO steps; neither schedule enabled | `qemu-smoke.yml:23`, `termux-nightly.yml:22,31-56` |
| F-07 | Low | "Nightly long fuzz gate" doesn't exist (schedules commented out); third fuzz target (`repl.FuzzSanitize`) excluded from `make fuzz` and CI | `ci.yml:117`, `Makefile:61-64`, `internal/repl/sanitize_test.go:132` |
| F-08 | Low | live-e2e: secret at job scope; failed `exec` skips `stop`, fresh leak waits out the 60-min sweeper age gate (fails loud, documented) | `live-e2e.yml:35-36,74-92` |
| F-09 | Low | Supply-chain nits: Docker base images tag- not digest-pinned (`:nonroot` floats); skills archive writes predictable `/tmp/golab-skills.tar.gz` (`>` follows pre-planted symlinks locally; CI ephemeral) | `Dockerfile:11,26,34`, `scripts/make-skills-archive.sh:13,29` |
| F-10 | Low | Installer platform gaps (fail-closed): no riscv64/freebsd mapping, no 386 cosign bootstrap in install.sh | `install.sh:313-322,461-468` |
| F-11 | Info | Docker image built from source in parallel to signed releases (not artefact promotion); release proof verifies local bytes + remote names, not re-downloaded bytes; sign-job tarball count is `>=13` not `==13`; `release` environment reviewer-gating depends on repo-admin settings (documented in CONFORMANCE, absent in RELEASING) | `docker.yml`, `release.yml:169-174,224-250` |
| F-12 | Info | Skills drift guard hardcodes its 6-file list; a future added file drifts undetected (§8) | `agentinstall_test.go:551-558` |

No critical or high-severity producer/verifier mismatch exists at HEAD: the
v0.1.6 (legacy bundle), v0.1.7 (SBOM predicate alias) and v0.1.8 (guard path)
failure classes are each closed by a producer fix **and** an automated guard,
and the live v0.6.0 artefacts were inspected and conform (§2.2).

## 10. Commands run (audit trail)

Baseline: `git rev-parse/status/log/tag/show` (HEAD `3d9b024`, clean tree,
annotated `v0.6.0` at `c34ca21`); full reads of all 7 workflows,
`.goreleaser.yaml`, `Makefile`, `install.sh/.ps1`, `Dockerfile`, `.golangci.yml`,
RELEASING/CONFORMANCE §4, AUDIT-INDEX, installer packaging, verifier sources.
Scripts: SHA-pin scan of all `uses:`; flag cross-check docs↔code; command
inventory from `register.go`/`Use:` strings; MCP tool inventory (code 46,
yml 46, USAGE list 43 unique); test-count recomputation (1111/187/34);
asset-count recomputation (49); packaging-hash vs `publishedV060` fixture
cross-check (10/10 match); `diff -rq` + SHA-256 of both skill trees; PyYAML
parse of 9 config files (all OK); `jq` guard-behaviour probe (exit 4 on
missing mediaType); tool-availability probes (`goreleaser`/`cosign`/`syft`/
`golangci-lint`/`docker`/`pwsh`/`winget`/`brew`/`nfpm` absent; `gh`, `jq`,
`ruby`, `agentskills`, `go1.27.4` present).
Tests run (targeted only): `go test ./internal/version
-run TestNumberMatchesLatestChangelogRelease` ✓;
`go test ./internal/agentinstall -run TestEmbeddedSkillsMatchRepo` ✓;
`go test ./internal/update -run TestPinnedWorkflowIdentityMatchesGolabRepo` ✓.
Validators: `agentskills validate` ×2 ✓; `ruby -c packaging/golab.rb` ✓.
Web (primary sources): GitHub API for goreleaser v2.20.3, cosign v2.6.5
(all 7 pinned digests match), syft v1.57.2, golangci-lint v2.15.0 + its
v2.15.0 JSON schema (`gosecSettings.excludes`, `formatters` verified);
cosign v2.6.5 `attest_blob.go` source (`NewBundleFormat` branch); golab
v0.6.0 release (49 assets), two published bundles parsed (v0.3 mediaType,
root DSSE, exact predicate URI), release run `48183352182` success, 30-run
CI sample + job-level detail for 2 failed runs. One docs.sigstore.dev fetch
timed out (noted, not relied on). Not run: `goreleaser check`/snapshot
(binary absent), `make check`/full suite (constraint), Docker build, live-e2e.
