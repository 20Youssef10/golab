---
title: Detached runs (ADR-001)
lede: "Submit long work to the VM, close the local process, and come back later with `jobs` and `logs`. No daemon, no keep-alive."
url: /detached-runs/
source_file: docs/adr-001-detached-runs.md
source_heading: Decision
---

`run --detach --ttl D` submits a remote child process with a watchdog that kills the process group at the deadline. The VM stays allocated until `golab stop`. `logs --until-exit` follows a run until its exit file appears.
