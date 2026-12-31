# golab — the Google Colab CLI, in Go

**One static binary. 17×–23× faster startup. Windows, macOS, Linux & Termux. 46 built-in MCP tools.**

[![Release](https://img.shields.io/github/v/release/20Youssef10/golab?sort=semver)](https://github.com/20Youssef10/golab/releases/latest)
[![Go](https://img.shields.io/badge/Go-1.27.5-00ADD8?logo=go&logoColor=white)](go.mod)
[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)
[![Docs](https://img.shields.io/badge/Docs-20youssef10.github.io%2Fgolab-teal)](https://20youssef10.github.io/golab/)
[![Platforms](https://img.shields.io/badge/Platforms-Linux_%7C_macOS_%7C_Windows_%7C_Termux_%7C_FreeBSD-lightgrey)](docs/04-platform-matrix.md)

`golab` is an **unofficial** Go implementation of Google's
[`google-colab-cli`](https://github.com/googlecolab/google-colab-cli). Provision
CPU/GPU/TPU Colab runtimes, run Python scripts or `.ipynb` notebooks, move files,
open SSH sessions, and expose Colab to AI agents via MCP — with no Python runtime,
no virtualenv, and no system `ssh` client required.

It targets upstream **`0.8.x+HEAD`** and shares the exact `~/.config/colab-cli/`
state layout, so you can switch from the Python `colab` CLI without
re-authenticating or losing sessions. This is a community port, not a Google
product. “Google” and “Colab” are trademarks of Google LLC.

![golab vs google-colab-cli startup demo](docs/assets/demo.svg)

## Benchmarks (`golab` vs `google-colab-cli`)

Local CLI overhead measured on Linux `x86_64` (2 vCPU, 7.8 GiB RAM, `golab` v1.0.3
static release binary vs `google-colab-cli` HEAD `8ba63ff17` on Python 3.12.16 via
`uv`; 30 warm runs for `golab`, 20 for `colab`, `os.wait4()` wall time and peak
RSS). See [docs/BENCHMARKS.md](docs/BENCHMARKS.md) for full methodology and
[scripts/bench.py](scripts/bench.py) to reproduce on your machine.

| Metric | `golab` v1.0.3 | `google-colab-cli` (Python 3.12) | Delta |
| :--- | ---: | ---: | ---: |
| `version` (median) | **28.36 ms** | 487.78 ms | **17.2× faster** |
| `--help` (median) | **29.69 ms** | 506.32 ms | **17.1× faster** |
| `new --help` (median) | **26.83 ms** | 491.88 ms | **18.3× faster** |
| `exec --help` (median) | **22.66 ms** | 500.03 ms | **22.1× faster** |
| `ssh --help` (median) | **23.96 ms** | 497.85 ms | **20.8× faster** |
| `run --help` (median) | **22.59 ms** | 509.75 ms | **22.6× faster** |
| `status` (empty `{}` cfg, median) | **23.47 ms** | 527.25 ms | **22.5× faster** |
| Peak RSS (`version`–`status`) | **31.7–32.0 MiB** | 72.1–76.0 MiB | **2.3×–2.4× less RAM** |
| Total installed footprint | **32.54 MiB** (1 binary) | 169.91 MiB (77.8 MiB venv + 92.1 MiB Python 3.12, 71 packages) | **5.2× smaller** |

![CLI Startup Latency: golab vs google-colab-cli](docs/assets/benchmark-latency.svg)

![Peak Memory Usage and Installed Disk Footprint](docs/assets/benchmark-footprint.svg)

*Scope note:* These figures measure local process startup, flag parsing, memory,
and disk footprint — not live Colab API or network latency (VM provisioning,
WebSocket execution, or Drive mounts). Where upstream still wins: first-party
Google maintenance and a smaller Python codebase (7.2k vs 42.2k prod LOC).

## Why Go

- **One static binary.** `CGO_ENABLED=0`, no Python runtime, no virtualenv, no
  system `ssh` or `ssh-keygen` to install.
- **Real cross-platform support.** First-class Windows (console handling,
  in-place self-update) and Termux (DNS/CA shim) alongside Linux, macOS,
  FreeBSD and `riscv64` — upstream officially supports only Linux and macOS.
- **Signed updates, not PyPI.** `golab update --install` checks published
  checksums, a cosign keyless signature and a signed SBOM before replacing
  the binary; the `install.sh`/`install.ps1` scripts verify the checksum
  and signature (SBOM attestation verification is via `golab update` or
  manual cosign — see Install).
- **Safe to pipe.** Program output goes to stdout; every `[colab] …` status line
  goes to stderr. `golab exec < code.py`, `golab ssh -- CMD` and
  `--output json|ndjson` produce clean, byte-exact streams.
- **Loud about failures.** Atomic state writes, corrupt-state aborts, explicit
  HTTP timeouts and typed errors instead of string matching.
- **Agent-native.** `golab mcp` exposes 46 MCP tools (22 read-only, 24
  confirm-gated) with JSON Schema enums and an optional bearer-token HTTP
  transport — in the same binary as the CLI.

## Install

Every method installs the same single **`golab`** binary (on Windows,
`golab.exe`). Put it on your `PATH`. The MCP server is the `golab mcp`
subcommand of that same binary — a copy named `golab-mcp` still dispatches to it.

### Quick one-line install

```bash
# Linux, macOS, Termux, WSL / Git Bash (verifies SHA-256 + cosign before extracting)
curl -fsSL https://raw.githubusercontent.com/20Youssef10/golab/main/install.sh | bash
```

```powershell
# Windows PowerShell (verifies SHA-256 + cosign before extracting)
irm https://raw.githubusercontent.com/20Youssef10/golab/main/install.ps1 | iex
```

Both scripts fetch the release archive for your platform, verify its SHA-256
checksum and cosign keyless signature against the pinned release identity
**before** extracting anything (cosign v2.6.5+ is bootstrapped from the pinned
sigstore release when missing or too old), and install the two Agent Skills
bundled in every archive unless opted out.

To inspect the script before running (recommended):

```bash
curl -fsSLO https://raw.githubusercontent.com/20Youssef10/golab/main/install.sh
bash install.sh                  # --version X.Y.Z | --dir DIR | --skills-dir DIR | --no-skills
```

```powershell
Invoke-WebRequest https://raw.githubusercontent.com/20Youssef10/golab/main/install.ps1 -OutFile install.ps1
.\install.ps1                    # -Version X.Y.Z | -InstallDir DIR | -SkillsDir DIR | -NoSkills
```

Verifying the signed SBOM attestation is done by `golab update --install` (or
manually with cosign — see
[Verify a release](docs/FAQ.md#how-do-i-verify-a-release)).

### Package managers & Go

| Method | Command |
| :--- | :--- |
| **Go toolchain** | `go install github.com/20Youssef10/golab/cmd/golab@latest` |
| **Homebrew** (formula) | `brew install https://raw.githubusercontent.com/20Youssef10/golab/main/packaging/golab.rb` |
| **Scoop** (Windows) | `scoop install https://raw.githubusercontent.com/20Youssef10/golab/main/packaging/golab.json` |
| **winget** (Windows) | `winget install 20Youssef10.golab` *(once merged; local manifests live in [`packaging/`](packaging/))* |
| **Docker** (distroless) | `docker run --rm ghcr.io/20youssef10/golab version` |

Manifests in [`packaging/`](packaging/) track every signed release automatically
(see [docs/RELEASING.md](docs/RELEASING.md) §4). You can also build `.deb`/`.rpm`/`.apk`
packages from a release binary with `nfpm package -f packaging/nfpm.yaml` (no
packages are published as release assets; the config deliberately carries no
checksum pin). For Docker, mount `~/.config/colab-cli` if the container must see
your existing sessions; interactive OAuth flows prefer a host terminal.

### Prebuilt archive (manual)

Download the `.tar.gz` (or `.zip` on Windows) for your OS/arch from
[GitHub Releases](https://github.com/20Youssef10/golab/releases/latest) together
with `checksums.txt`, the `.sigstore.json` bundle and the
`*.sbom.sigstore.json` attestation, verify them (see
[Verify a release](docs/FAQ.md#how-do-i-verify-a-release)), then extract `golab`
onto your `PATH`.

### Build from source

```bash
git clone https://github.com/20Youssef10/golab.git
cd golab
make build   # produces ./golab, CGO_ENABLED=0
```

### Updating

`golab update --install` replaces the binary in place after verifying checksums,
the cosign signature and the signed SBOM (downgrades are refused). Re-running an
installer or package-manager upgrade works too.

## Quick start

```bash
golab new -s demo --gpu t4                      # allocate a named T4 runtime
echo 'print(2 + 2)' | golab exec -s demo        # run code from stdin
golab run train.py --gpu t4                     # fresh VM, run script, release it
golab sessions                                  # list what is still allocated
golab stop -s demo                              # shut it down
```

With only one active session you can omit `-s`; `golab` selects it
automatically and tells you on stderr which one it picked.

For an AI agent, the shortest path is:

```bash
golab mcp --transport stdio                    # desktop agent
GOLAB_MCP_AUTH_TOKEN="$(openssl rand -hex 32)" golab mcp --transport http \
  --addr 127.0.0.1:8080
```

HTTP binds to loopback by default. Wildcard binds require both
`--allow-interfaces` and `GOLAB_MCP_AUTH_TOKEN` to be set.

## Commands at a glance

| Area | Commands |
|---|---|
| Sessions | `new` (`--ttl`, `--wait-capacity`), `sessions` (`--web`), `status` (`--watch`), `stop` (`--all`, `--verify`), `restart-kernel`, `attach`, `reap` (`--dry-run`), `use`, `wait` |
| Execution | `exec` (`-f`, `--env`, `--timeout`, `--secret`, `--env-file`, `--json`, `--output-image`), `repl`, `run` (script or `.ipynb`; `--detach --ttl`, `--max-cu`, `--lockfile`, `--bundle`, `-p`), `resume`, `jobs`, `logs ID [-f --until-exit]` |
| VM inspection | `ps` (alias `top`), `cat`, `tail [-f]`, `grep`, `du`, `find`, `fetch [--sha256]` |
| Files | `ls`, `rm`, `upload` / `download` (`-r`), `edit`, `sync [--watch]` |
| Reproducibility | `env freeze [-s -o]`, `bundle record`, `bundle verify [--env]`, `run --bundle --out` |
| Config & state | `init [--force]`, `config get\|set\|unset\|list\|path`, `use NAME\|--clear`, `state migrate [--dry-run\|--apply]` |
| Remote access | `ssh` (`-- CMD`, `--proxy-mode`, `--rm`, `--force`) |
| Automation | `install`, `drivemount`, `auth` (hidden) |
| Account & info | `usage`, `cost [--since --json]` (CU only), `url`, `log [-f]`, `pay`, `whoami` (hidden), `version`, `help`, `completion` |
| Maintenance | `update [--verify-only PATH]`, `doctor [--fix --apply]`, `compat report [--json]`, `trace -- <cmd>`, `logout`, `readme`, `skill`, `test-public-api` (hidden) |
| Go-only extras | `audit`, `budget`, `agentout` |

**Spend safety.** `cost` reports observed compute units (CU only,
account-level, no prices) and `run --max-cu N --enforce` guards a run against
the same balance; `reap` unassigns orphaned server runtimes. `new --ttl D`
records a local expiry checked on every invocation (no daemon). See
[docs/USAGE.md](docs/USAGE.md) for flags and caveats.

## Global flags and environment

| Flag | Default | Environment | Meaning |
|---|---|---|---|
| `-c`, `--client-oauth-config` | `~/.colab-cli-oauth-config.json` | — | Custom OAuth client JSON; a missing file falls back to the bundled client. |
| `--config` | `<config dir>/sessions.json` | `COLAB_SESSIONS_FILE` | Alternate session-state file. |
| `--auth` | `oauth2` | `COLAB_AUTH` | `oauth2` or `adc` (case-insensitive). |
| `--scopes` | `full` | `COLAB_SCOPES` | `full` (default) or `minimal` OAuth scope set; `minimal` cannot mount Drive. |
| `--public-api` / `--no-public-api` | tunnel API | `COLAB_CLI_PUBLIC_API` | Choose the control-plane path. |
| `--output` | `text` | `COLAB_OUTPUT` | `text`, `json` or `ndjson`; diagnostics stay on stderr. |
| `--explain` | off | — | Print a redacted dry-run plan for billable commands and exit. |
| `--yes` | off | `COLAB_ASSUME_YES` | Assume yes for non-destructive confirmations. Never bypasses a budget guard. |
| `--logtostderr` | off | `COLAB_DEBUG=1` | Verbose logs on stderr. |

Additional environment overrides: `COLAB_CONFIG_DIR`, `COLAB_CLI_REQUEST_TIMEOUT`,
`COLAB_CLI_ASSIGN_RETRIES`, `COLAB_CLI_RETRY_BACKOFF`, `GOLAB_BUDGET_FILE`,
`GOLAB_SESSION`, `GOLAB_TRACE` / `GOLAB_TRACE_UNSAFE_BODIES`,
`GOLAB_LIVE_PROBES`, `GOLAB_MCP_AUTH_TOKEN`, `NO_COLOR`, `VISUAL`/`EDITOR`.
The complete table is in [docs/USAGE.md](docs/USAGE.md).

## Configuration paths

`golab` uses the same `colab-cli` directory name as the Python CLI, so an
existing installation is picked up automatically.

| Platform | Base config directory |
|---|---|
| Linux / macOS / Termux | `~/.config/colab-cli/` |
| Windows | `%APPDATA%\colab-cli\` |

Inside it: `sessions.json` (active runtimes and proxy tokens), `settings.json`
(update throttle and API probes), `history/` (per-session JSONL event logs and
the capped REPL history). Override the base with `COLAB_CONFIG_DIR`, or just the
session file with `--config` / `COLAB_SESSIONS_FILE`. Temporary files prefer
`$TMPDIR` (Termux: `$PREFIX/tmp`); caches live in `~/.cache/colab-cli` or
`$XDG_CACHE_HOME/colab-cli`.

## Status (v1.0.3)

`v1.0.3` is the current release (2026-12-14). Recent patches:

- **v1.0.3** — Drive consent polling: `new`/`run --mount-drive` and
  `drivemount --wait-for-consent` now attempt the real propagation Confirm each
  poll iteration instead of dry-run probes that could never observe a completed
  browser consent.
- **v1.0.2** (2026-12-11) — update check: explicit `golab update` always
  re-checks instead of answering from the 24h-throttled cache, failed installs
  no longer stamp `last_check`, and the legacy PyPI `update_url` migration
  persists on load.
- **v1.0.1** (2026-12-11) — drivemount consent timing: the kernel mount timeout
  now outlasts the consent poll, mount cell failures surface to creation-time
  callers, and polling mounts never block on stdin.

**v1.0.0** (2026-12-10; annotated tag `v1.0.0` at `37b490b`, release run
`48541081801`) was the first stable release: it inherits the `v0.6.0`
single-binary MCP merge (`golab mcp`, with argv0 compatibility for legacy
`golab-mcp` copies), the 46-tool MCP surface with cell-level notebook tools,
`golab init-gcp-project`, structured `sessions`/`status`/`jobs --json` and
parallel recursive uploads (`upload -r -j`, default 4), and adds the
post-`v0.6.0` hardening and architecture rounds, opt-in `--mount-drive` on
`new`/`run`, and the pre-release security and bug scans. One breaking change:
the MCP `--auth-token` flag is removed — supply the HTTP bearer token only
through `GOLAB_MCP_AUTH_TOKEN`. The signed self-update was proved live against
the published release: a checksum-verified `v0.6.0` binary self-updated to
`1.0.0` through the signed path.

CI, `golangci-lint` and `govulncheck` are green on the release commit. The full
layered evidence ledger is [docs/CONFORMANCE.md](docs/CONFORMANCE.md); the
change list is [CHANGELOG.md](CHANGELOG.md).

**Live proof, with its limits.** Billable CPU-VM live e2e passes have covered
`new`, `status`, `ls`, `exec` (text/JSON/secrets), `run` (script and notebook),
`ssh`, piped `repl`, upload/download, `install`, `restart-kernel`, `log`,
`stop --verify` and `resume` error paths, ending with an empty `golab sessions`.
Those are real end-to-end passes on one machine class — not certification of
every platform, feature or failure mode.

**Still human-only / not proven:** OAuth re-consent, Drive browser approval,
interactive-TTY `repl`/`ssh`, real Windows and Termux devices, and induced
WebSocket-drop recovery. They are tracked in
[docs/REMEDIATION.md](docs/REMEDIATION.md) and
[docs/CONFORMANCE.md](docs/CONFORMANCE.md); nothing here is blanket live
certification.

## Security in one paragraph

`golab` stores refresh tokens only, never access tokens or client secrets. Token
files are 0600, symlink/FIFO/TOCTOU-refusing, keyring-first with a file
fallback, and written with temp + fsync + rename + parent-dir fsync. SSH uses
per-runtime TOFU host-key pinning (`--accept-host-key` strengthens verification,
it never bypasses it). Self-update (`golab update --install`) verifies
SHA-256 → cosign keyless (Fulcio + Rekor + SCT) → signed CycloneDX SBOM →
strict extraction before replacing the binary; the install scripts verify
checksum + signature and extract strictly, with SBOM attestation verification
available via `golab update` or manual cosign. Redaction is enforced by sentinel
tests across runtime, contents, colabapi, sshx, history and the MCP runner.
Report issues privately through
[GitHub Security Advisories](https://github.com/20Youssef10/golab/security/advisories/new);
the full policy is [SECURITY.md](SECURITY.md).

## Documentation

- [Documentation site](https://20youssef10.github.io/golab/) — searchable,
  responsive, with the full command and MCP surface.
- [docs/INDEX.md](docs/INDEX.md) — the documentation map.
- [docs/USAGE.md](docs/USAGE.md) — command-by-command guide and recipes.
- [docs/BENCHMARKS.md](docs/BENCHMARKS.md) — `golab` vs `google-colab-cli`
  benchmark methodology, charts, and results.
- [docs/CONFORMANCE.md](docs/CONFORMANCE.md) — what is proven, faked, or
  human-only.
- [docs/RELEASING.md](docs/RELEASING.md) — the signed release process and the
  49-asset manifest decision.
