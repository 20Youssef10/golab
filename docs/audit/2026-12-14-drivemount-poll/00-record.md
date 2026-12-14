# Drive consent polling live failure — record (2026-12-14)

Orchestrator-owned. Base HEAD: `41f0bcb` (v1.0.2, CI all green).

## Live report (user, 2026-12-14)

`golab new --mount-drive` created session `c5d868`, opened the Drive
consent page, then after ~5m40s reported:

```text
[colab] Drive credentials could not be propagated.
[colab] Server said: context deadline exceeded: last propagation probe failed
...
ValueError: mount failed
[colab] --mount-drive: drive.mount failed: ValueError: mount failed
```

Immediately afterwards, plain `golab drivemount` on the same session
succeeded via the interactive path ("Press Enter…" → "Credentials
propagated. Resuming mount…" → "Mounted at /content/drive").

## Diagnosis

The two paths diverge in `internal/cli/automation.go` (`mountDrive`
hook goroutine) only in how they wait for browser consent:

- Interactive (works): show URL → wait for Enter → `CredProp.Confirm`
  (POST `dryrun=false`).
- Polling (`new`/`run --mount-drive`, `drivemount --wait-for-consent`):
  show URL → `pollForConsent` repeatedly probing
  `CredentialsPropagation` — a GET plus a **dry-run** POST
  (`dryrun=true`) — waiting for `success=true`, then `Confirm`.

A dry-run probe can never observe a completed consent. Upstream
`google-colab-cli` 0.8.1 `commands/automation.py` (fetched from PyPI
for this investigation) contains no polling at all: dry-run POST →
challenge → Enter → `dryrun=false` POST judged by HTTP 200. The
control plane's dry-run reports whether propagation *would* be
needed and issues the redirect; the actual authorization state
change is consumed by the `dryrun=false` Confirm. `fakecolab`
encodes the same semantics (dry-run always unauthorized when a
propagate URL is set; `dryrun=false` always success) — but the
polling tests scripted an invented "dry-run flips to success on
poll" behaviour, so the suite never modelled the real plane here.

Net effect: the poll burned the full 300s budget, reported failure,
sent the deferred `colab_reply` unpropagated, and the kernel mount
died with `ValueError: mount failed` at its 330s timeout.

## Fix (test-first)

- `internal/cli/automation.go`: the polling probe now mints a fresh
  XSRF token via `CredentialsPropagation` and attempts the real
  `Confirm` (`dryrun=false`) each iteration — the exact step the
  interactive path takes after Enter. A refused attempt
  (`success=false` or a transient error retained by
  `pollForConsent`) means consent has not landed yet; the first
  attempt after the browser consent propagates and ends the poll.
  The trailing `Confirm` is skipped when the poll already propagated
  (`propagated` flag); interactive/`--yes` paths unchanged.
- `internal/cli/automation_test.go`: `propagationScript` learns
  scripted Confirm outcomes (`confirms []bool`, intercepted
  `dryrun=false` POSTs) and `stickyDryRun` (dry-runs stay
  unauthorized forever, modelling the real plane).
  `TestDriveMountWaitForConsentSkipsStdin` rewritten as the
  regression test: sticky-unauthorized dry-runs, Confirm refused
  twice then propagated; asserts exit 0, "Credentials propagated",
  zero stdin reads, no Enter prompt, exactly 3 Confirm attempts, and
  the `colab_reply` delivered. (On the old code this test cannot
  pass: the dry-run probe observes unauthorized until the 300s poll
  deadline, so no propagation message and zero Confirm attempts.)
- Stale "first poll flips it" comments in the session/run/detach
  polling tests corrected (scripts unchanged; they still pass
  because the poll now ignores the dry-run result and the fake
  answers the Confirm with success).
- `CHANGELOG.md` `[Unreleased]` entry; `docs/USAGE.md` polling
  description corrected in the same commit.

Verification: no local builds on this host (CI is the verifier);
`make check` on the fix commit must be green before any release
step. Rules: British English; no fabricated live claims — the live
re-proof is the user's own `new --mount-drive` run on the fixed
binary.

## Outcome (2026-12-14)

- Fix landed in `eb231ae`; first CI red was lint only (now-unused
  `propagationScript.count`) → removed in `842bf56`, all workflows
  green. Regression test passes in CI as written.
- Bump `25e68e4`, CI green; annotated tag `v1.0.3` at `25e68e4`;
  release run 49202224793 completed success after owner approval
  (49 assets, no draft/prerelease).
- **Live proof:** checksum-verified v1.0.2 linux-arm64 binary
  self-updated via the signed path to 1.0.3 (first attempt hit a
  network timeout; the immediate retry re-checked and installed —
  no throttle freeze), reports `golab 1.0.3`, `doctor` exit 0. The
  requester's installed binary was updated to 1.0.3 the same way.
- Packaging pins refreshed manually for v1.0.3 in `f724858`
  (published-checksums hash cross-checked; its ci run lost only the
  macos-latest job to a runner cancellation, all other jobs green).
- **Packaging automation added in `b151580`** (requester-suggested):
  `release.yml` gains a `packaging` job (`needs: sign`, no separate
  environment gate) that runs the pin script against the
  just-published `checksums.txt`, commits as `github-actions[bot]`,
  pushes with rebase retries, and dispatches `ci.yml` on the new
  HEAD (`workflow_dispatch` trigger added; `GITHUB_TOKEN` pushes do
  not trigger workflows, and `workflow_dispatch` is exempt from that
  guard, so no PAT secret is required). `update-packaging.py` now
  also bumps leftover previous-version packaging comments and
  regenerates the install-scripts guard fixture, absorbing the
  former manual `sed` + ad-hoc fixture steps; verified idempotent
  against v1.0.3 (zero diff). First live exercise is the next
  release. CI on `b151580`: attempt 1 failed two `internal/runtime`
  cancellation-timing tests on a loaded macos-15-intel runner
  (unrelated to the diff); attempt 2 green.
- This record commit re-verifies on final HEAD.
- **Docs pass (same day, requester-prompted):** README Install
  restructured to document every method with exact commands —
  verified `install.sh`/`install.ps1` (previously described only in
  prose, with no fetch+run command anywhere), `go install`, manual
  archive, Homebrew/Scoop/winget/nfpm from `packaging/` with honest
  channel status, the GHCR distroless image, source build, and
  updating; README Status reformatted as a patch list; RELEASING §2
  job count corrected and §4 rewritten for the automated packaging
  job; FAQ gained an install/update entry; docs-site distribution
  lede (was still v1.0.0) and quickstart card refreshed;
  INSTALL-TERMUX gained the installer shortcut note. No functional
  changes.
- **winget submission automation (requester-prompted):** the release
  workflow gains a `winget` job (windows-latest, `needs: packaging`
  for tag runs; manual `workflow_dispatch` from `main` for the
  initial submission/retry) that stages the three pinned manifests
  and submits them verbatim to `microsoft/winget-pkgs` via
  `wingetcreate submit` (pinned v1.28.1.0, SHA-256 verified; token
  via `WINGET_CREATE_GITHUB_TOKEN` env only, never argv). A version
  already upstream is skipped; the job warns and submits nothing
  until the maintainer classic PAT (`public_repo` only) exists as
  repo secret `WINGET_TOKEN`. RELEASING §4/§2, the installer-manifest
  bump checklist and the README winget bullet updated.
- **First winget submission live:** with `WINGET_TOKEN` set by the
  maintainer, dispatch run 49254697552 exposed a pwsh exit-code trap
  (`gh api` 404 leaking into the step exit code; fixed in `463dd13`);
  run 49255169131 then failed `winget validate` ("Schema header not
  found" on all three manifests; headers added in `da419da`, hash
  verification of wingetcreate itself passed throughout). Run
  49256305966 succeeded: **PR
  https://github.com/microsoft/winget-pkgs/pull/506074** opened
  ("New package: 20Youssef10.golab version 1.0.3", three manifest
  files); upstream validation checks were pending at record time and
  the CLA bot requires the maintainer's own
  `@microsoft-github-policy-service agree` reply before merge.
  Subsequent releases submit automatically via the `winget` job.
  This record commit re-verifies on final HEAD.
