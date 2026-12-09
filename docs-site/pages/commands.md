---
title: Commands map
lede: "Every top-level command in `golab help`, grouped by area. Flags and exit codes live in the canonical user guide."
url: /commands/
source_file: docs/USAGE.md
source_heading: 6. Utilities and Go-only extras
---

The command surface is grouped below. Use the site search (`Ctrl K`) to find a command or flag.

| Area | Commands |
|---|---|
| Sessions | `new`, `sessions`, `status`, `stop`, `restart-kernel`, `attach`, `reap`, `use`, `wait` |
| Execution | `exec`, `repl`, `run`, `resume`, `jobs`, `logs` |
| VM inspection | `ps`, `cat`, `tail`, `grep`, `du`, `find`, `fetch` |
| Files | `ls`, `rm`, `upload`, `download`, `edit`, `sync` |
| Reproducibility | `env freeze`, `bundle record`, `bundle verify`, `run --bundle` |
| Config & state | `init`, `config`, `use`, `state migrate` |
| Remote access | `ssh` |
| Automation | `install`, `drivemount`, `init-gcp-project`, `auth` |
| Account & info | `usage`, `cost`, `url`, `log`, `pay`, `whoami`, `version`, `help`, `completion` |
| Maintenance | `update`, `doctor`, `compat`, `trace`, `logout`, `mcp`, `readme`, `skill` |
| Go-only extras | `audit`, `budget`, `agentout` |
