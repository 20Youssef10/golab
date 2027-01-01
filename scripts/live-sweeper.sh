#!/usr/bin/env bash
# Live-e2e orphan/leak sweeper (docs/07 §9 safety rule 2).
#
# Drives the structured surface only: `golab sessions --json` for the plan
# and `golab reap --yes` for orphans. No awk field scraping and no
# sessions.json mtime heuristics: ages come from each session's persisted
# created_at in the JSON document.
#
# DRY RUN BY DEFAULT: set APPLY=1 to actually stop old named sessions and
# reap orphans. Parse failures, a missing python3, or a failing
# `sessions --json` call are fail-safe: the sweeper exits non-zero and
# mutates nothing. Under APPLY=1 a session whose `stop` fails is reported on
# stderr, counted in `failed=` (never in `stopped=`), and makes the run exit
# non-zero after its summary line; orphans are still reaped first.
set -euo pipefail

COLAB_BIN="${COLAB_BIN:-golab}"
max_age="${MAX_AGE_MIN:-60}"
apply="${APPLY:-0}"

if ! command -v "$COLAB_BIN" >/dev/null 2>&1 && [[ ! -x "$COLAB_BIN" ]]; then
  echo "sweeper: COLAB_BIN '$COLAB_BIN' not found" >&2
  exit 1
fi
if ! command -v python3 >/dev/null 2>&1; then
  echo "sweeper: python3 is required to parse 'sessions --json' safely" >&2
  exit 1
fi

json="$("$COLAB_BIN" sessions --json 2>/dev/null)" || {
  echo "sweeper: 'sessions --json' failed; refusing to act on unparsed state" >&2
  exit 1
}

tmp="$(mktemp)"
trap 'rm -f "$tmp"' EXIT

# Plan phase (python3 stdlib only): prints human lines to stdout and a
# machine-readable plan file ($tmp) with STOP<TAB>name lines and
# ORPHANS<TAB>count / UNKNOWN<TAB>count lines. Any parse error exits
# non-zero before $tmp is trusted by the action phase.
PLAN_JSON="$json" PLAN_OUT="$tmp" MAX_AGE_MIN="$max_age" python3 - <<'PY'
import json, os, sys
from datetime import datetime, timezone

raw = os.environ.get("PLAN_JSON", "")
try:
    doc = json.loads(raw)
except Exception as e:
    print(f"sweeper: failed to parse sessions --json: {e}", file=sys.stderr)
    sys.exit(2)
sessions = doc.get("sessions") if isinstance(doc, dict) else None
if not isinstance(sessions, list):
    print("sweeper: sessions --json has no sessions list; refusing to act", file=sys.stderr)
    sys.exit(2)
try:
    max_age = int(os.environ.get("MAX_AGE_MIN", "60"))
except ValueError:
    print("sweeper: MAX_AGE_MIN must be an integer", file=sys.stderr)
    sys.exit(2)

now = datetime.now(timezone.utc)
stops, orphans, unknown = [], 0, 0
for s in sessions:
    if not isinstance(s, dict):
        print("sweeper: malformed session entry; refusing to act", file=sys.stderr)
        sys.exit(2)
    name = s.get("name") or "?"
    endpoint = s.get("endpoint") or ""
    if s.get("local") is not True:
        orphans += 1
        print(f"sweeper: ORPHAN endpoint={endpoint} has no local record; reap handles it")
        continue
    created_raw = s.get("created_at") or ""
    age_min = None
    if created_raw:
        try:
            created = datetime.fromisoformat(str(created_raw).replace("Z", "+00:00"))
            if created.tzinfo is None:
                created = created.replace(tzinfo=timezone.utc)
            age_min = int((now - created.astimezone(timezone.utc)).total_seconds() // 60)
        except Exception:
            age_min = None
    if age_min is None:
        unknown += 1
        print(f"sweeper: '{name}' has no usable created_at; keeping (age unknown)")
        continue
    if age_min < max_age:
        print(f"sweeper: '{name}' is {age_min}m old (< {max_age}m), keeping")
        continue
    stops.append(name)
    print(f"sweeper: '{name}' is {age_min}m old (>= {max_age}m)")

with open(os.environ["PLAN_OUT"], "w") as f:
    for name in stops:
        f.write(f"STOP\t{name}\n")
    f.write(f"ORPHANS\t{orphans}\n")
    f.write(f"UNKNOWN\t{unknown}\n")
PY

orphans="$(awk -F '\t' '$1=="ORPHANS"{print $2}' "$tmp")"
stopped=0
failed=0
while IFS=$'\t' read -r kind name; do
  [[ "$kind" == "STOP" ]] || continue
  if [[ "$apply" == "1" ]]; then
    echo "sweeper: unassigning '$name'"
    # Count a session as stopped only when `stop` succeeds. A failed stop is
    # reported and counted in `failed`; it makes the apply run exit non-zero
    # after the summary line instead of being folded into the stopped total.
    if "$COLAB_BIN" stop -s "$name" >/dev/null 2>&1; then
      stopped=$((stopped + 1))
    else
      echo "sweeper: stop '$name' failed" >&2
      failed=$((failed + 1))
    fi
  else
    echo "sweeper: DRY-RUN would stop '$name'"
  fi
done <"$tmp"

if [[ "$apply" == "1" ]]; then
  if (( orphans > 0 )); then
    echo "sweeper: reaping $orphans orphan(s) via reap --yes"
    "$COLAB_BIN" reap --yes >/dev/null
  fi
  echo "sweeper: stopped=$stopped failed=$failed orphans=$orphans apply=$apply"
  # A session that refused to stop is a billable leak, like an orphan: fail
  # so the caller (and a human) notices instead of seeing exit 0.
  if (( failed > 0 )); then
    echo "sweeper: FAIL - $failed stop(s) failed; re-run with APPLY=1 or stop them by hand" >&2
    exit 1
  fi
  exit 0
fi

echo "sweeper: stopped=$stopped orphans=$orphans apply=$apply (dry-run)"
# Orphans are billable leaks: fail in dry-run too so a human notices and
# re-runs with APPLY=1 (which drives reap --yes) deliberately.
if (( orphans > 0 )); then
  echo "sweeper: FAIL - $orphans orphan(s); re-run with APPLY=1 to reap them" >&2
  exit 1
fi
