# Frequently asked questions

Short answers to the questions that come up most often. For full details, see
the [user guide](USAGE.md), the [migration guide](MIGRATION.md) and the
[compatibility declaration](COMPAT.md).

## Is `golab` official?

No. It is an unofficial, community-written Go implementation of Google's Colab
CLI. It is not endorsed by or affiliated with Google LLC. “Google” and “Colab”
are trademarks of Google LLC. The project is Apache-2.0 licensed and includes
portions derived from `google-colab-cli`, © Google LLC.

## Which version of the upstream CLI does it target?

Upstream HEAD `0abf82d` — the `v0.8.0` tag plus five commits — analysed on
2026-11-23. That includes `stop --all`, `--public-api` / `--no-public-api`,
`test-public-api`, the `ssh --force` equivalent and the Drive propagation fix.
`golab version` prints `golab 1.0.3 (compatible with google-colab-cli
0.8.x+HEAD)`.

## How do I install `golab`, and how do I update it?

The short version is in the README's Install section: the verified
`install.sh` / `install.ps1` installers (checksum + cosign signature
checked before anything is extracted; Agent Skills included),
`go install github.com/20Youssef10/golab/cmd/golab@latest`, a manual
release archive, the Homebrew/Scoop/winget/nfpm manifests in
`packaging/`, the distroless `ghcr.io/20youssef10/golab` image, or a
source build (`make build`). On Termux, see
[INSTALL-TERMUX.md](INSTALL-TERMUX.md). To update an existing binary,
run `golab update --install` — it verifies checksums, signature and
SBOM before replacing the binary and refuses downgrades — or simply
re-run your installer/package manager. See
[How do I verify a release?](#how-do-i-verify-a-release) for the
manual verification commands.

## What OAuth scopes does `golab` request?

The default (`--scopes full`, also `COLAB_SCOPES=full`) requests the same six
scopes as upstream: `openid`, `userinfo.profile`, `userinfo.email`,
`cloud-platform`, **`colaboratory`** and `drive.file`. The `colaboratory` scope
is mandatory — without it `/tun/m/*` returns 401/403. `--scopes minimal`
requests only `openid`, `email` and `colaboratory`; it cannot mount Drive.
Changing mode forces a fresh browser consent — a legacy/full token is never
silently reused with a narrower grant.

With `--auth adc` (Application Default Credentials), `gcloud auth
application-default login` may ignore requested scopes, so supply them at login
time:

```bash
gcloud auth application-default login --scopes=openid,https://www.googleapis.com/auth/cloud-platform,https://www.googleapis.com/auth/userinfo.email,https://www.googleapis.com/auth/colaboratory
```

Check what you actually have with `golab whoami` (hidden command); it prints
scopes and expiry, never the token.

## Why do I get “No active sessions”?

`golab` uses a shared session-resolution rule: an explicit `-s NAME` wins;
otherwise it uses the unique local session; with zero sessions it prints `No
active sessions found. Create one with 'golab new'.`, and with several it lists
the names and asks you to choose. Run `golab sessions` to see what exists. A
session can disappear because it was stopped, expired, or pruned after a
terminal 404/401. If the server shows assignments that you do not recognise
locally, they appear as `[?]` orphans — clean them up explicitly with
`golab reap --dry-run` first, then `golab reap`.

## SSH says HTTP 429 — what should I do?

Colab limits concurrent SSH sessions per runtime. First try:

```bash
golab ssh --force -s NAME
```

`--force` kills stale sshd children through the kernel before dialling (bounded
to 10 seconds; diagnostics on stderr). If that does not help, stop stale
sessions with `golab stop -s NAME` or `golab stop --all`, then reconnect. See
[USAGE.md §4](USAGE.md#4-remote-access-ssh).

## What do 412, quota errors and 503 mean?

- **412 / “Allocation refused (precondition failed)”** usually means too many
  active sessions or a temporary capacity limit. Stop a session, wait, or try a
  different accelerator.
- **Backend rejected accelerator / quota error** means your account is not
  entitled to that GPU/TPU. Try `--gpu T4` or drop `--gpu`/`--tpu` for CPU.
- **503 / timeouts on high-VRAM shapes** have been reported upstream (issue
  #273) for G4/A100/L4 and `--high-mem`. `golab` validates hardware before
  allocating, retries and reconciles assignments, and turns these into
  actionable messages rather than raw failures. Live behaviour on paid accounts
  is not proven in this release.

## Why is `--high-mem` ignored?

For L4, V5E1 and V6E1 there is only one machine shape, so `golab` prints
`[colab] --high-mem ignored: this accelerator only offers one machine shape.`
and continues. For other accelerators it requests the high-RAM shape. The same
notice appears for `new`, `run` and `ssh` when they create a runtime.

## Does the proxy 411 problem (upstream #270) affect `golab`?

Upstream's body-less POSTs get HTTP 411 behind some forward proxies. `golab`
implements the code-level fix: for POSTs with no body it sets
`ContentLength = -1` and attaches an empty reader, so `net/http` emits chunked
transfer instead of `Content-Length: 0`. GETs and requests that carry a body
keep the normal `Content-Length` calculation. A run through a real forward proxy
is still human-gated, so treat this as implemented-but-not-live-proven rather
than unimplemented. If you hit HTTP 411 behind a proxy, record the proxy
configuration and report it. Do not work around it by disabling TLS
verification.

## How do I set up Termux?

Install the `linux_arm64` (or matching `linux_arm`) release archive, or install
Go inside Termux and run
`go install github.com/20Youssef10/golab/cmd/golab@latest`. There is no
`GOOS=android` artefact — the correct build is the Linux binary running under
Termux. `golab` installs a DNS resolver and CA-bundle shim at startup (using
`$PREFIX/etc/resolv.conf` and `$PREFIX/etc/tls/cert.pem`), prefers `$PREFIX/tmp`
for temporary files, and uses `termux-open-url` for browser links. Real-device
checks are still human-gated, so treat this as best-effort support.

## What about Windows consoles and terminals?

`golab` enables and restores Windows VT console modes, uses `rundll32` for
browser URLs, `notepad` as the default editor, and `CONIN$` for interactive
Drive confirmation. Self-update moves the running executable aside, installs the
new bytes and rolls back on failure; leftover `.old` files are removed on the
next start. Configuration lives in `%APPDATA%\colab-cli\`. The Windows
device/TTY matrix is part of the remaining human verification; see
[REMEDIATION.md](REMEDIATION.md).

## Where are my credentials stored?

- **OAuth2:** in the OS keyring (service `google-colab-cli`, user
  `oauth_token`), probed with a 5-second timeout. If no keyring is available, a
  `0600` file in the config directory is used. A Python `token.json` is imported
  once, with the same symlink/FIFO/TOCTOU refusal as the token store.
- **ADC:** credentials are managed by `gcloud`, not by `golab`.
- Only the **refresh token** is persisted; access tokens are minted on demand.
  `golab whoami` never prints a token, and tokens are redacted from logs and
  errors.
- `exec --secret NAME` / `--env-file PATH` inject local values into the kernel
  but never persist them or echo them into stdout, stderr, history or JSON;
  Colab Web UI secrets are not read.

Config directory: `~/.config/colab-cli/` on Linux/macOS/Termux,
`%APPDATA%\colab-cli\` on Windows; override with `COLAB_CONFIG_DIR`. Run
`golab audit` for a local report on file modes and token-store tier.

## How do I rotate credentials or switch accounts?

```bash
golab logout
golab whoami        # confirm the active identity
```

`logout` clears the local OAuth token, blanks cached proxy tokens in
`sessions.json` and resets the API capability cache. It deliberately does
**not** revoke the token at Google (the bundled client id belongs to the Cloud
SDK) and does **not** stop VMs. Under `--auth=adc` it prints
`gcloud auth application-default revoke` guidance. If sessions were left
running under the old account, stop them with `golab stop --all`. Named accounts
are managed with `golab account add|list|use|remove|show`.

## Can agents and CI consume `golab` output?

Yes. Set `COLAB_OUTPUT=json` or `--output ndjson` to wrap stdout in the stable
`golab/1` schema:

```json
{"schema":"golab/1","type":"info","text":"..."}
{"schema":"golab/1","type":"output","text":"..."}
{"schema":"golab/1","type":"error","text":"..."}
```

`golab exec --json` adds one NDJSON record per executed cell (`cell_index`,
`cell_id`, `status`, outputs, data, error) with the same exit codes as text
mode. Diagnostics stay on stderr, and the interactive OAuth prompt also moves to
stderr in structured mode so stdout stays byte-clean. `--explain` prints a
redacted plan for billable commands before any network call, and `--yes` (or
`COLAB_ASSUME_YES=1`) handles non-destructive confirmations without bypassing
budget enforcement. `golab agentout` lets you test your consumer without a VM.
See [USAGE.md §7](USAGE.md#7-structured-output-plans-and-confirmations).

## How does the MCP server work?

`golab mcp` wraps the CLI in the official MCP Go SDK — same binary, no
separate `golab-mcp` download (a copy named `golab-mcp` still works via argv0
dispatch; the standalone `cmd/golab-mcp` binary is a deprecated shim kept
for existing installs). It exposes 46 tools: 22 read-only and 24
confirm-gated (some only when a write or billable flag is set). Code is sent on stdin, never spliced
into argv, and every mutating tool requires `confirm: true`. The default
transport is stdio. For HTTP, supply the bearer token through the
environment:

```bash
GOLAB_MCP_AUTH_TOKEN="$(openssl rand -hex 32)" golab mcp --transport http \
  --addr 127.0.0.1:8080
```

The default bind is loopback; a wildcard bind (`0.0.0.0`, `::`, empty host) is
refused unless both `--allow-interfaces` is passed and
`GOLAB_MCP_AUTH_TOKEN` is set. Only
`/mcp` and `/healthz` are mounted; `/` returns a 404 pointer. `colab_detach`
submits a detached run; `colab_jobs` and `colab_logs` observe it. See
[docs-site MCP page](https://20youssef10.github.io/golab/mcp/) and
[docs/USAGE.md](USAGE.md#12-mcp-server-golab-mcp).

## Why is the chatter on stderr?

Because stdout must be usable as data. The Python CLI prints `[colab] …`
progress lines on stdout, which breaks `echo 'code' | colab exec | jq` and makes
`ssh -- CMD` byte streams unusable. `golab` sends all of its own diagnostics to
stderr and keeps stdout for program output. This is a deliberate, documented
deviation (DEC-07).

## How do I verify a release?

The supported path is `golab update --install`. It checks the published
checksums, verifies a cosign keyless signature tied to the project's OIDC
identity (`20Youssef10/golab`), requires a Rekor proof / signed certificate
timestamp, and refuses a release without a signed SBOM attestation for your
platform. It also refuses downgrades and signer-identity mismatches. For manual
verification, download the `.tar.gz`, its checksums, the `.sigstore.json`
bundle and the `*.sbom.sigstore.json` attestation from the matching GitHub
Release and check them with `cosign verify-blob` /
`cosign verify-blob-attestation --type https://cyclonedx.org/schema/bom-1.5`.
**Use cosign v2.6.5 or newer:** releases are signed with
`--new-bundle-format` (sigstore v0.3 protobuf); cosign v2.4.1 reports the
misleading `bundle does not contain cert for verification` and cannot verify
these bundles. `install.sh` / `install.ps1` reject older cosign versions with an
actionable error. The exact predicate URI matters: the `cyclonedx` alias makes
cosign emit `https://cyclonedx.org/bom`, which `golab` rejects.

## What has not been tested live?

Everything that needs a Google account, a billable VM or a real terminal beyond
the recorded passes: interactive OAuth re-consent, Drive browser approval,
`repl` and `ssh` TTY sessions, real Windows and Termux devices, induced
WebSocket-drop recovery, and GET-only wire captures for the inferred response
shapes. Unit tests, fakes, lint, cross-builds and golden fixtures are green,
but they are not live proof of those flows. The full list is in
[REMEDIATION.md](REMEDIATION.md#human-required-items-not-closed-by-this-release).

## Do I need Python or OpenSSH installed?

No. `golab` is a static `CGO_ENABLED=0` binary with an embedded Jupyter/kernel
client and SSH client. The Python package can stay installed during migration —
the two tools use the same state files but have different binary names.
`golab` does not generate an OpenSSH config file. `golab ssh --proxy-mode`
exists if you specifically want to bridge an external OpenSSH client; add a
block like this to your OpenSSH client config yourself (`~/.ssh/config` on
Unix-like systems, `%USERPROFILE%\.ssh\config` on Windows):

```sshconfig
Host colab-train
    HostName 127.0.0.1
    User root
    ProxyCommand golab ssh --proxy-mode -s train
    StrictHostKeyChecking accept-new
    UserKnownHostsFile ~/.ssh/known_hosts_golab
```

Then `ssh colab-train` connects through the bridge (`-s train` is your golab
session name; proxy mode creates the named session on first connect if it is
not known locally). `accept-new` records the runtime's host key in the
dedicated `known_hosts_golab` file on first use, so OpenSSH still pins it —
that is OpenSSH's own trust-on-first-use, separate from the embedded client's
`known_hosts.json` pins. If the `golab` executable's path contains spaces,
quote it in `ProxyCommand`: single-quote it for the Unix shell
(`ProxyCommand '/opt/my tools/golab' ssh --proxy-mode -s train`), and
double-quote it on Windows
(`ProxyCommand "C:\Program Files\golab\golab.exe" ssh --proxy-mode -s train`).

## Upstream's `colab auth` hangs (issue #269). Does `golab`?

The code path is different: upstream discards the `stdin_hook` return value, so
the kernel's `input()` never gets an `input_reply`. `golab`'s runtime hook
explicitly sends `input_reply` with the prompt taken from `content.prompt`, and
prints the prompt text rather than a raw message dict. We consider this a
code-level fix, but it still needs a live human run before we claim it as
proven.

## Can I keep my existing Python sessions?

Yes. `golab` reads the same `sessions.json`, `settings.json` and history logs
and uses the same config directory, so `golab sessions` should show your
existing runtimes without re-login. Walk through [MIGRATION.md](MIGRATION.md)
for the details, including `--config`, `--no-public-api` and token-store
behaviour.

## How do I report a bug or a security issue?

For bugs and feature requests, read [CONTRIBUTING.md](../CONTRIBUTING.md) and
open an issue with the `golab version` output, the exact command, the stderr
log (with tokens redacted) and whether you were using a TTY. Do **not** post
security issues publicly — follow [SECURITY.md](../SECURITY.md). Never attach
raw token values, authorization headers or OAuth codes.
