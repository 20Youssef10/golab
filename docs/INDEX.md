# golab documentation index

> **Published documentation site:** <https://20youssef10.github.io/golab/> —
> searchable, responsive, with the full command and MCP surface. The site is
> generated from these files by `docs-site/generate.py`; canonical prose stays
> in `docs/*.md`, and the code wins when prose and code disagree.

> **Current release: v1.0.3 (2026-12-14).** First stable release line with
> single-binary MCP (`golab mcp`, 46 tools with cell-level notebook tools),
> `init-gcp-project`, structured `sessions`/`status`/`jobs --json`, parallel
> uploads, opt-in `--mount-drive`, Drive consent polling fixes, and the
> AUDIT-05 P0/P1 hardening pass. See [CHANGELOG.md](../CHANGELOG.md) and
> [CONFORMANCE.md](CONFORMANCE.md). The dated design docs 01–08 describe
> v0.1.0; use them for rationale, not for current status.

## Project in one paragraph

`golab` is an unofficial, single-binary Go implementation of Google Colab's
command-line client. It rents a Colab VM (CPU/GPU/TPU), attaches to its Jupyter
kernel through the runtime proxy, runs code, moves files, opens SSH and
releases the VM. It keeps the Python CLI's commands, flags, exit codes and
on-disk state layout so users can switch without re-logging-in, while fixing
the upstream defects (unsafe state writes, code injection, missing timeouts,
unbounded logs, unsigned self-update) and adding Go-only commands (`doctor`,
`audit`, `budget`, `bundle`, `sync`, `agentout`) plus a 46-tool MCP server.
There is no daemon: each command authenticates, does one job and exits.

**Compatibility target:** `googlecolab/google-colab-cli` **0.8.x+HEAD**.
Module path: `github.com/20Youssef10/golab`; binary: `golab` (MCP is
`golab mcp`); Go 1.27.5 with `CGO_ENABLED=0`. See [COMPAT.md](COMPAT.md) for
the exact drift status and [CHANGELOG.md](../CHANGELOG.md) for what shipped
in v1.0.3.

> ⚠️ **Proof status — read before trusting any "done" claim.** Billable CPU-VM
> live e2e passes have covered the core session, execution, file, SSH and
> inspection tiers on one machine class. CI runs the full test matrix
> (`-race` where supported), `golangci-lint`, `govulncheck`, goleak, the
> redaction/path scans and the golden fixture net. This is not blanket
> certification: OAuth re-consent, Drive browser approval, interactive-TTY
> `repl`/`ssh`, real Windows/Termux devices and induced WS-drop recovery remain
> human-only. [CONFORMANCE.md](CONFORMANCE.md) is the per-layer ledger.

## Track 1 — Users (install, use, switch)

1. [README](../README.md) — what golab is, install and quick start.
2. [USAGE](USAGE.md) — command-by-command guide and common recipes.
3. [BENCHMARKS](BENCHMARKS.md) — `golab` vs `google-colab-cli` local CLI overhead.
4. [MIGRATION](MIGRATION.md) — switching from the Python `colab` CLI.
5. [FAQ](FAQ.md) — troubleshooting, platform notes, safety and quotas.
6. [COMPAT.md](COMPAT.md) — exact upstream drift.
7. [CHANGELOG.md](../CHANGELOG.md) — release history.

## Track 2 — Contributors (implement and verify)

1. [AGENTS.md](../AGENTS.md) — non-negotiable mandates, security and workflow.
2. [09-implementation-contracts.md](09-implementation-contracts.md) — package
   ownership and the API contract between packages.
3. [03-go-architecture.md](03-go-architecture.md) — layout and the ADRs.
4. [07-testing-and-conformance.md](07-testing-and-conformance.md) — test layers
   and how to port an upstream test.
5. [AUDIT-INDEX.md](AUDIT-INDEX.md) — the findings the code was remediated
   against.
6. [REMEDIATION.md](REMEDIATION.md) — the finding-by-finding tracker and its
   remaining human-only checks.
7. [CONFORMANCE.md](CONFORMANCE.md) — the per-layer evidence ledger.
8. [05-command-parity.md](05-command-parity.md) — the command surface.
9. [06-roadmap.md](06-roadmap.md) — sequencing.

## Track 3 — Researchers / Protocol (ground truth)

1. [01-python-cli-analysis.md](01-python-cli-analysis.md) — how upstream works,
   its defects (D-1…D-11) and the contracts downstream code relies on.
2. [02-protocol-spec.md](02-protocol-spec.md) — reconstructed control-plane and
   data-plane wire spec, with 🟢/🟡/🔴 confidence markers.
3. [04-platform-matrix.md](04-platform-matrix.md) — OS/architecture, Termux and
   Windows realities, distribution channels.
4. [08-risks-decisions-security.md](08-risks-decisions-security.md) — the
   decision log and security rationale behind deliberate deviations.
5. [AUDIT-00-live-upstream.md](AUDIT-00-live-upstream.md) and
   [AUDIT-02-protocol-security.md](AUDIT-02-protocol-security.md) — the live
   upstream snapshot and unresolved wire/security probes.

## Release and security

- [RELEASING.md](RELEASING.md) — signed release process, asset manifest and
  channel pins.
- [../SECURITY.md](../SECURITY.md) — reporting, supported versions, scope.
- [../CONTRIBUTING.md](../CONTRIBUTING.md) — local checks and PR expectations.
- [../DEPENDENCIES.md](../DEPENDENCIES.md) — direct dependency rationale.
- [../GOVERNANCE.md](../GOVERNANCE.md) — maintainer and decision rules.
