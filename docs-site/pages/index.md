---
title: Overview & status
lede: "golab is an unofficial, single-binary Go port of Google Colab's CLI. One binary, no daemon, signed releases, and a 42-tool MCP server for agents."
url: /
source_file: docs/INDEX.md
source_heading: Project in one paragraph
---

<section class="hero">
  <span class="hero-kicker"><span class="status-dot" aria-hidden="true"></span> v0.5.0 · 42 MCP tools · 49 signed assets</span>
  <p class="hero-title">Colab, from the terminal.<br><span class="hero-accent">Without the Python runtime.</span></p>
  <p class="lede">Create runtimes, run Python and notebooks, move files, open SSH and script the whole workflow with one static binary — then hand the same surface to an AI agent over MCP.</p>
  <div class="hero-cta">
    <a class="button button-primary" href="/golab/quickstart/">Get started</a>
    <a class="button" href="/golab/commands/">Commands map</a>
    <a class="button" href="/golab/mcp/">MCP server</a>
  </div>
  <div class="highlight"><pre><code>golab new -s demo --gpu t4
echo 'print(2 + 2)' | golab exec -s demo
golab run train.py --gpu t4
golab stop -s demo</code></pre></div>
</section>

<div class="stat-grid">
  <div class="stat"><b>1</b><span>static binary, no daemon</span></div>
  <div class="stat"><b>42</b><span>MCP tools, 22 gated</span></div>
  <div class="stat"><b>49</b><span>signed release assets</span></div>
  <div class="stat"><b>13</b><span>OS/arch platforms</span></div>
</div>

## Why golab

<div class="card-grid">
  <a class="card" href="/golab/security/"><strong>Signed supply chain</strong><span>SHA-256 → cosign keyless + Rekor → signed SBOM → strict extraction.</span></a>
  <a class="card" href="/golab/commands/"><strong>Byte-clean output</strong><span>Program output on stdout, diagnostics on stderr, `golab/1` JSON on demand.</span></a>
  <a class="card" href="/golab/spend-safety/"><strong>Spend safety</strong><span>Validate before allocate, CU guards, TTL enforcement, orphan reaping.</span></a>
  <a class="card" href="/golab/mcp/"><strong>Agent-native</strong><span>42 MCP tools with schema enums and confirm gating on every mutation.</span></a>
</div>

## Canonical project summary
