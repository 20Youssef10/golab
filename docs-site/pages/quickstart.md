---
title: Quickstart
lede: "Install the static binary, allocate a runtime, run one piece of Python, and release the VM."
url: /quickstart/
source_file: docs/USAGE.md
source_heading: 1. Session lifecycle
---

<div class="card-grid">
  <a class="card" href="/golab/distribution/"><strong>1 · Install</strong><span>Verified installer, Go install, signed archive, package manager, or source build.</span></a>
  <a class="card" href="#1-session-lifecycle"><strong>2 · Allocate</strong><span>`golab new -s demo --gpu t4`</span></a>
  <a class="card" href="#2-executing-code"><strong>3 · Execute</strong><span>stdin, file or notebook through the Jupyter kernel.</span></a>
  <a class="card" href="#1-session-lifecycle"><strong>4 · Release</strong><span>`golab stop -s demo` — never leave a billable VM behind.</span></a>
</div>

```bash
golab new -s demo --gpu t4
echo 'print(2 + 2)' | golab exec -s demo
golab sessions
golab stop -s demo
```

If you have exactly one active session, `-s` can be omitted. With several, `golab` lists them and asks you to choose.
