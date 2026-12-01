---
title: Reproducibility
lede: "Freeze the Python environment and record a provenance bundle so a run can be replayed or audited."
url: /reproducibility/
source_file: docs/USAGE.md
source_heading: Reproducibility
---

`env freeze` records Python, `pip freeze` and GPU into a deterministic lockfile. `bundle record` writes a provenance manifest; `bundle verify` re-checks it, optionally in a fresh VM with `--env`.
