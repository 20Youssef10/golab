---
title: VM inspection
lede: "Read the running VM through server-side polling: processes, files, disk usage, search and verified downloads."
url: /vm-inspection/
source_file: docs/USAGE.md
source_heading: VM inspection
---

Every inspection command is bounded (`--max-*`) and executes a small server-side snippet. `tail -f` is poll-based and not byte-perfect across rotation; `fetch --sha256` verifies the downloaded bytes.
