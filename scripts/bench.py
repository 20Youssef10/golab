#!/usr/bin/env python3
"""Benchmark local CLI overhead for golab vs google-colab-cli.

Zero external dependencies (Python 3 standard library only).
Measures wall time, CPU time (user + sys), peak RSS (via os.wait4),
and sequential throughput across offline CLI commands.
"""
import argparse
import json
import os
import shutil
import statistics
import subprocess
import sys
import tempfile
import time
from pathlib import Path


def measure_cmd(cmd: list[str], env: dict[str, str], runs: int, warmup: int) -> dict:
    for _ in range(warmup):
        p = subprocess.Popen(cmd, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, env=env)
        os.wait4(p.pid, 0)

    wall_ms: list[float] = []
    user_ms: list[float] = []
    sys_ms: list[float] = []
    max_rss_kb: list[int] = []
    exit_codes: set[int] = set()

    for _ in range(runs):
        t0 = time.perf_counter_ns()
        p = subprocess.Popen(cmd, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, env=env)
        _, status, rusage = os.wait4(p.pid, 0)
        t1 = time.perf_counter_ns()
        exit_codes.add(os.waitstatus_to_exitcode(status))
        wall_ms.append((t1 - t0) / 1e6)
        user_ms.append(rusage.ru_utime * 1000.0)
        sys_ms.append(rusage.ru_stime * 1000.0)
        max_rss_kb.append(rusage.ru_maxrss)

    wall_sorted = sorted(wall_ms)
    p95_idx = min(len(wall_sorted) - 1, int(round(0.95 * (len(wall_sorted) - 1))))
    return {
        "runs": runs,
        "exit_codes": sorted(exit_codes),
        "wall_median_ms": round(statistics.median(wall_ms), 2),
        "wall_mean_ms": round(statistics.mean(wall_ms), 2),
        "wall_min_ms": round(min(wall_ms), 2),
        "wall_max_ms": round(max(wall_ms), 2),
        "wall_p95_ms": round(wall_sorted[p95_idx], 2),
        "wall_stdev_ms": round(statistics.stdev(wall_ms), 2) if runs > 1 else 0.0,
        "cpu_total_median_ms": round(
            statistics.median([u + s for u, s in zip(user_ms, sys_ms)]), 2
        ),
        "max_rss_median_mb": round(statistics.median(max_rss_kb) / 1024.0, 2),
        "ops_per_sec": round(1000.0 / statistics.mean(wall_ms), 2),
    }


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--golab", default="golab", help="Path or name of golab binary")
    parser.add_argument("--colab", default="colab", help="Path or name of colab binary")
    parser.add_argument("--golab-runs", type=int, default=30)
    parser.add_argument("--colab-runs", type=int, default=20)
    parser.add_argument("--warmup", type=int, default=3)
    parser.add_argument("--json", action="store_true", help="Emit JSON instead of a table")
    args = parser.parse_args()

    golab = shutil.which(args.golab) or args.golab
    colab = shutil.which(args.colab) or args.colab

    if not os.path.isfile(golab) or not os.access(golab, os.X_OK):
        print(f"error: golab executable not found: {args.golab}", file=sys.stderr)
        return 1
    if not os.path.isfile(colab) or not os.access(colab, os.X_OK):
        print(f"error: colab executable not found: {args.colab}", file=sys.stderr)
        return 1

    with tempfile.TemporaryDirectory(prefix="golab_bench_") as tmp:
        empty_sessions = os.path.join(tmp, "sessions.json")
        Path(empty_sessions).write_text("{}")

        env = os.environ.copy()
        env["COLAB_CONFIG_DIR"] = tmp
        env["NO_COLOR"] = "1"

        workloads = [
            ("version", [golab, "version"], [colab, "version"]),
            ("--help", [golab, "--help"], [colab, "--help"]),
            ("new --help", [golab, "new", "--help"], [colab, "new", "--help"]),
            ("exec --help", [golab, "exec", "--help"], [colab, "exec", "--help"]),
            ("ssh --help", [golab, "ssh", "--help"], [colab, "ssh", "--help"]),
            ("run --help", [golab, "run", "--help"], [colab, "run", "--help"]),
            (
                "status (empty cfg)",
                [golab, "--config", empty_sessions, "status"],
                [colab, "--config", empty_sessions, "status"],
            ),
        ]

        results = {}
        for name, gcmd, ccmd in workloads:
            g_res = measure_cmd(gcmd, env=env, runs=args.golab_runs, warmup=args.warmup)
            c_res = measure_cmd(ccmd, env=env, runs=args.colab_runs, warmup=args.warmup)
            speedup = (
                round(c_res["wall_median_ms"] / g_res["wall_median_ms"], 1)
                if g_res["wall_median_ms"] > 0
                else 0.0
            )
            mem_ratio = (
                round(c_res["max_rss_median_mb"] / g_res["max_rss_median_mb"], 1)
                if g_res["max_rss_median_mb"] > 0
                else 0.0
            )
            results[name] = {
                "golab": g_res,
                "colab": c_res,
                "speedup_x": speedup,
                "mem_ratio_x": mem_ratio,
            }

    if args.json:
        print(json.dumps(results, indent=2))
        return 0

    print("| Workload | golab median | colab median | Speedup | golab RSS | colab RSS | RAM ratio |")
    print("| :--- | ---: | ---: | ---: | ---: | ---: | ---: |")
    for name, r in results.items():
        g, c = r["golab"], r["colab"]
        print(
            f"| `{name}` | {g['wall_median_ms']:.2f} ms | {c['wall_median_ms']:.2f} ms "
            f"| **{r['speedup_x']:.1f}x** | {g['max_rss_median_mb']:.2f} MiB "
            f"| {c['max_rss_median_mb']:.2f} MiB | **{r['mem_ratio_x']:.1f}x** |"
        )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
