# Benchmarks: `golab` vs `google-colab-cli`

Local CLI overhead benchmark comparing the `golab` v1.0.3 static Go release
binary against upstream [`googlecolab/google-colab-cli`](https://github.com/googlecolab/google-colab-cli)
(HEAD `8ba63ff17` on Python 3.12.16 via `uv`).

## Scope and Caveats

These measurements cover **local process overhead only**: startup latency, CPU
time, peak RSS memory, disk footprint, and offline error-handling behaviour.

Live Colab network operations (VM provisioning, WebSocket code execution,
`upload`/`download` throughput, and Drive mounting) require an authenticated
Google account and were not measured here. In practice, live operations are
dominated by API and network round-trip times, though CLI startup overhead
compounds quickly in agent tool loops, shell scripts, and CI pipelines.

## Environment

- **OS:** Linux `6.12.105+` (`x86_64`)
- **CPU / RAM:** 2 vCPU, 7.8 GiB RAM
- **`golab`:** `v1.0.3` release binary (`golab_1.0.3_linux_amd64.tar.gz`,
  SHA-256 verified against `checksums.txt`, `CGO_ENABLED=0`)
- **`colab`:** `google-colab-cli` `0.1.dev1+g8ba63ff17` installed from source
  with `uv tool install --python 3.12` (71 Python packages on CPython `3.12.16`)
- **Harness:** [`scripts/bench.py`](../scripts/bench.py) — 3 warmup runs per
  command, then 30 timed runs (`golab`) / 20 timed runs (`colab`) using
  `os.wait4()` for exact wall time, `ru_utime` + `ru_stime`, and `ru_maxrss`.

![CLI Startup Latency: golab vs google-colab-cli](assets/benchmark-latency.svg)

![Peak Memory Usage and Installed Disk Footprint](assets/benchmark-footprint.svg)

## Startup, CPU & Memory Results

| Workload | `golab` Median (p95) | `colab` Median (p95) | Speedup | `golab` CPU | `colab` CPU | `golab` RSS | `colab` RSS | RAM Ratio |
| :--- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `version` | 28.36 ms (32.91) | 487.78 ms (505.84) | **17.2×** | 27.96 ms | 485.30 ms | 31.83 MiB | 72.08 MiB | **2.3×** |
| `--help` | 29.69 ms (33.98) | 506.32 ms (541.82) | **17.1×** | 27.71 ms | 499.72 ms | 31.95 MiB | 73.25 MiB | **2.3×** |
| `new --help` | 26.83 ms (31.88) | 491.88 ms (546.60) | **18.3×** | 29.35 ms | 490.75 ms | 31.70 MiB | 75.15 MiB | **2.4×** |
| `exec --help` | 22.66 ms (25.72) | 500.03 ms (518.77) | **22.1×** | 25.24 ms | 498.70 ms | 31.70 MiB | 75.18 MiB | **2.4×** |
| `ssh --help` | 23.96 ms (28.50) | 497.85 ms (530.63) | **20.8×** | 26.79 ms | 497.18 ms | 31.67 MiB | 73.35 MiB | **2.3×** |
| `run --help` | 22.59 ms (25.27) | 509.75 ms (528.92) | **22.6×** | 25.11 ms | 509.11 ms | 31.71 MiB | 75.13 MiB | **2.4×** |
| `status` (empty `{}` cfg) | 23.47 ms (28.21) | 527.25 ms (543.31) | **22.5×** | 26.37 ms | 526.74 ms | 31.83 MiB | 75.95 MiB | **2.4×** |

Both CLIs are CPU-bound on process startup and package initialisation rather
than I/O. `golab` spends ~20–29 ms on startup largely due to package `init()`
work across its bundled dependencies (`sigstore-go`, `go-tuf`, `glamour`,
`chroma`, and the Go MCP SDK).

### Throughput (Sequential Invocations)

| Workload | `golab` ops/s | `colab` ops/s |
| :--- | ---: | ---: |
| `version` | 34.93 | 2.05 |
| `--help` | 32.97 | 1.96 |
| `new --help` | 37.24 | 2.01 |
| `exec --help` | 43.33 | 2.01 |
| `ssh --help` | 41.43 | 2.00 |
| `run --help` | 43.86 | 1.98 |
| `status` (empty `{}` cfg) | 41.69 | 1.89 |

### Empty-State `status` Behaviour

Both binaries exited `1` when passed an isolated `{}` `sessions.json`:

- **`golab`:** empty `stdout`, immediate `stderr` error
  (`[colab] Corrupt state file: ... empty, null or {} state file`).
- **`colab`:** printed an update-check notice to `stdout`, emitted a missing OS
  keyring warning to `stderr`, and started an interactive OAuth consent prompt
  before aborting on EOF.

## Installed Footprint

| Metric | `golab` v1.0.3 | `google-colab-cli` (Python 3.12) |
| :--- | ---: | ---: |
| Compressed release tarball | 11.75 MiB | — |
| Installed binary / venv | 32.54 MiB | 77.84 MiB (71 packages) |
| Runtime dependency (CPython 3.12.16) | 0 MiB (static) | 92.08 MiB |
| **Total disk footprint** | **32.54 MiB** | **169.91 MiB** (**5.2× larger**) |

## Reproducing

Run the bundled script with both binaries installed on your `PATH` (or pass
explicit paths):

```bash
python3 scripts/bench.py --golab golab --colab colab
```
