# Pre-release (v1.0.0) security + bug scan — record (2026-12-10)

Orchestrator-owned. HEAD under review: `6c6c9a6` (CI all green).
User-approved sequence: scan → fix all findings → version bump 1.0.0
(`internal/version` + CHANGELOG `[Unreleased]`→`[1.0.0]`, guard-tested) →
CI green on the bump commit → annotated tag `v1.0.0` → release workflow
(build `--skip=publish` → sign cosign/SBOM → `gh release create
--verify-tag` + proof guards; check `release` environment reviewers) →
live self-update proof from a 0.6.x binary → packaging pin refresh from
published `checksums.txt` → polish (0.6.0 example outputs → 1.0.0,
distroless commit-tag re-check).

Rules: no local builds (CI verifies); scan agents read-only; fix agents
test-first; British English; no fabricated fixtures/live claims (the
self-update proof is a real run against the published release).

| # | Scan | Agent | Output | Status |
|---|---|---|---|---|
| 1 | Security audit (fresh, post-remediation delta) | `security/security-lead` | `01-security-scan.md` | ⏳ running |
| 2 | Bug scan (correctness, post-refactor) | `elite/principal-code-reviewer` | `02-bug-scan.md` | ⏳ running |
| 2026-12-09 | Requester findings list received (conformance proof gaps, fuzz nightly, url --host validation, god-package metrics, coverage headline/gate key bug, L5/L6 recurring proof, make check≠CI, installer SBOM wording, literal {} corrupt-abort, resume redactor, equal-version/SBOM-predicate/redaction-script/goleak-check items, MCP plaintext+env residuals, windows console-handler registry doc, docs/03 drift + count off-by-one). Code-fixable subset (url validation, {} corrupt, SBOM predicate, redaction script, MCP warn+env scrub, docs/03 drift, coverage-gate subpackage aggregation, Makefile check alignment, nightly fuzz workflow) folded into the running fix batch as items A–K. Not code-fixable pre-release: wire fixtures/L4 artefacts (human capture, attested), B-12 step 6 (documented blocked), live-e2e scheduling (spends CU — left manual), release-env reviewers (checked at release step) |
| 2026-12-10 | Scans returned: security GO (no Critical/High/Medium; Lows N-01..03 fixed at integration, Info residuals documented); bugs APPROVE WITH NOTES (no P0/P1/P2, 12 P3s). Fix batch implemented P3-1..12 + requester items A–K. CI iterations: `7473b6f` red (trailing-data test expectation, {} fixtures) → `41336a9` green; bump `35db922` red (golden version fixture, distroless commit-tag buildx resolution) → `37b490b` green |
| 2026-12-10 | **v1.0.0 released:** annotated tag `v1.0.0` at `37b490b` pushed; release run 48541081801 completed success after owner approval at the newly configured `release` environment gate (required reviewer 20Youssef10, self-review allowed; previously protection_rules was empty/bookkeeping). 49 assets published (16 archives + sigstore bundles + SBOMs + checksums.txt), no draft/prerelease. **Live proof:** checksum-verified v0.6.0 linux-arm64 binary self-updated via `golab update --install --yes` (signed path) to 1.0.0, reports `golab 1.0.0`, `doctor` exit 0. Packaging pins refreshed from published checksums (`b3aa132`, hash cross-checked). Distroless pin re-checked 2026-12-10: current index `8ce6dd87…`, pinned alias `nonroot-4112abb8…` verified resolving to it |
| 2026-12-10 | **v1.0.1 drivemount fix + release sequence:** live v1.0.0 repro (kernel 120s mount timeout < 300s consent poll; post-propagation stdin hang) fixed in `d49b116` (timeout_ms=330000, failOnCellError for creation-time paths, noLocalStdin polling short-circuit; drivemount command semantics preserved). Bump `11a8784` + golden fixture `26b450d` → toolchain 1.27.5 `032fab2` (6 stdlib vulns) → x/net v0.64.0 + x/crypto v0.60.0 `87cebfe` (GO-2026-7051; sums via sum.golang.org, local go tooling segfaults on Termux). All CI green on `87cebfe`; annotated tag `v1.0.1` pushed, release run 48679572213 succeeded after owner approval (49 assets). **Live proof:** 1.0.0 binary self-updated to 1.0.1 via signed path (fresh-HOME run; first attempt hit the persisted last_check throttle), reports `golab 1.0.1`, `doctor` exit 0. Packaging pins refreshed to v1.0.1 from published checksums + guard fixture regenerated (`cdbb6be`). This record commit re-verifies on final HEAD |
