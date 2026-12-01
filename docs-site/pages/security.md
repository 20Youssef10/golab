---
title: Security & redaction
lede: "Secrets never reach logs, argv, environment dumps or errors. State writes are atomic; TLS verification is never disabled in release builds."
url: /security/
source_file: docs/08-risks-decisions-security.md
source_heading: 3. Security model
---

The security model is layered: refresh-token-only persistence, symlink-refusing file stores, TOFU SSH pinning, a signed update chain, and sentinel-tested redaction. Report issues privately via GitHub Security Advisories.
