---
title: Spend safety
lede: "Billable work is gated before allocation: validate hardware and scripts locally, inspect account-level CU, set TTLs, and reap orphaned runtimes."
url: /spend-safety/
source_file: docs/USAGE.md
source_heading: Spend guard for `run`
---

`golab` never allocates before validating the request locally. `--explain` prints a redacted plan for any billable command, `run --max-cu N --enforce` guards a run against the account balance, `new --ttl D` records an expiry checked on every invocation, and `reap` cleans orphaned server runtimes.
