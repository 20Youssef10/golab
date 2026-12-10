#!/usr/bin/env bash
# Coverage gate (docs/07 §11 / AUDIT-03 §4.2).
#
# Usage: scripts/coverage-gate.sh [coverage.out]
#
# Aggregates statement coverage per Go package from a profile produced by
# `go test -coverprofile=coverage.out ./...` (use `-covermode=atomic`). The
# default minimum is 80% for the non-ratchet gate packages (docs/07 §11);
# override with COVERAGE_MIN (global) or COVERAGE_MIN_<pkg> (e.g.
# COVERAGE_MIN_sshx=80). No profile entry for a package is treated as 0%.
#
# Ratcheted packages are not yet targeted at 80%, so their floors are
# pinned just below CURRENT measured values. The gate is a non-regression
# check for those — it fails only if coverage drops — and
# COVERAGE_MIN_<pkg> still overrides a ratchet floor. The global
# COVERAGE_MIN (CI temporarily floors the original five at 70%) deliberately
# does not apply to ratchet packages, otherwise CI would fail them while
# they are still being raised.
#
# Measured 2026-12-08 (`go test -covermode=atomic -coverprofile=... ./...`,
# linux/arm64, CGO_ENABLED=0; the CI quality-gates job runs the same command
# on ubuntu-latest): platform 40.6%, app 73.7%, state 77.8%, sshx 79.1%,
# cli 80.8%, update 80.2%, auditsec 81.0%, agentinstall 83.0%, mcpserver
# 85.7%, budget 88.6%, detach 76.6%, doctorfix 79.1%. Item I (2026-12-10):
# the awk aggregation now buckets by internal/<first segment>, so the cli
# row sums internal/cli PLUS its B-12 subpackages (shared/compatcmd/
# auditcmd/logoutcmd) — previously keyed cli/<sub> and invisible to the
# gate. The Dec 9 CI run (48410656793, old basis) measured cli 80.30%
# (4552/5669) and, newly gated here, contents 67.6% — hence the contents
# ratchet at 65 (just below measured, same convention as siblings). Wave-2 (AUDIT-05
# Track 5) added mcpserver/agentinstall/detach/update/budget/auditsec/
# doctorfix/cli as ratchets at measured-minus-margin so the expanded gate
# passes on the tree it lands on under either COVERAGE_MIN=70 (CI) or the
# 80% default; state/sshx (below 80 today) ratcheted likewise. colabapi,
# runtime and auth stay on the global floor (all measured above 80%).
set -euo pipefail

cd "$(dirname "$0")/.."
profile="${1:-dist/coverage.out}"
if [[ ! -f "$profile" ]]; then
  echo "FAIL: coverage profile '$profile' not found (run 'make coverage')" >&2
  exit 1
fi

default_min="${COVERAGE_MIN:-80}"
# Gate packages from docs/07 §11, the ratcheted platform/app/state/sshx
# packages, and the Wave-2 additions (AUDIT-05 Track 5 item 2). Extend here
# as more packages are gated.
packages=(colabapi runtime state sshx auth platform app mcpserver agentinstall detach update budget auditsec doctorfix cli contents)

# Aggregate by package directory using statement counts (accurate, not a mean
# of per-function percentages). Output: "<pkg> <pct> <covered> <total>".
report="$(awk '
  /^mode:/ { next }
  NF >= 3 {
    loc = $1; stmts = $2 + 0; count = $3 + 0
    n = split(loc, a, ":")
    file = a[1]
    m = split(file, parts, "/")
    # Gate packages are addressed as internal/<pkg>. The bucket is
    # internal/<first component after "internal">, so files in
    # SUBpackages aggregate into their parent gate package: e.g.
    # internal/cli/compatcmd/compat.go and internal/cli/shared/*.go count
    # toward the "cli" bucket (summed covered/total statements across
    # internal/cli and all its subpackages), not toward escaped
    # two-component keys like "cli/compatcmd" that no gate row matched
    # (item I — the old last-two-components keying let the B-12 cli
    # subpackages escape the ratchet entirely). Files outside internal/
    # keep their full path as the key and match no gate row.
    pkg = file
    for (i = 1; i <= m; i++) {
      if (parts[i] == "internal" && i < m) { pkg = "internal/" parts[i+1]; break }
    }
    total[pkg] += stmts
    if (count > 0) covered[pkg] += stmts
  }
  END {
    for (pname in total) {
      pct = total[pname] > 0 ? (100 * covered[pname] / total[pname]) : 0
      printf "%s %.2f %d %d\n", pname, pct, covered[pname], total[pname]
    }
  }
' "$profile")"

fail=0
printf '%-12s %8s %8s %s\n' PACKAGE COVERAGE MINIMUM STATUS
for pkg in "${packages[@]}"; do
  var="COVERAGE_MIN_${pkg}"
  # Ratchet floors: just below current measured coverage (see header). A
  # package-specific override wins; the global default covers the rest.
  case "$pkg" in
    platform)      ratchet_min=38 ;;
    app)           ratchet_min=71 ;;
    state)         ratchet_min=75 ;;
    sshx)          ratchet_min=77 ;;
    mcpserver)     ratchet_min=83 ;;
    agentinstall)  ratchet_min=81 ;;
    detach)        ratchet_min=74 ;;
    update)        ratchet_min=78 ;;
    budget)        ratchet_min=86 ;;
    auditsec)      ratchet_min=79 ;;
    doctorfix)     ratchet_min=77 ;;
    cli)           ratchet_min=78 ;;
    contents)      ratchet_min=65 ;;
    *)             ratchet_min="" ;;
  esac
  if [[ -n "${!var:-}" ]]; then
    min="${!var}"
  elif [[ -n "$ratchet_min" ]]; then
    min="$ratchet_min"
  else
    min="$default_min"
  fi
  row="$(printf '%s\n' "$report" | awk -v want="internal/$pkg" '$1 == want { print; exit }')"
  if [[ -z "$row" ]]; then
    pct="0.00"; covered=0; totald=0
  else
    read -r _ pct covered totald <<<"$row"
  fi
  status="PASS"
  if awk -v p="$pct" -v m="$min" 'BEGIN { exit !(p + 0 < m + 0) }'; then
    status="FAIL"
    fail=1
  fi
  printf '%-12s %7s%% %7s%% %s (%s/%s stmts)\n' "$pkg" "$pct" "$min" "$status" "$covered" "$totald"
done

if (( fail != 0 )); then
  echo "coverage gate: FAIL (docs/07 §11 target is ${default_min}%)" >&2
  exit 1
fi
echo "coverage gate: OK"
