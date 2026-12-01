---
title: Two planes, two credentials
lede: "One static binary, no daemon: commands authenticate, do one job and exit. The control plane and data plane use different, deliberately short-lived credentials."
url: /architecture/
source_file: docs/03-go-architecture.md
source_heading: 2. Repository layout
---

The control plane uses OAuth (or ADC) to assign runtimes and mint proxy tokens; the data plane uses the runtime proxy token for the Jupyter kernel, Contents API and SSH. The two credentials never cross.
