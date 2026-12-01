# Documentation site

This directory builds <https://20youssef10.github.io/golab/>. It is a
dependency-light static generator — no Jekyll, no framework, no CDN, no
analytics. Canonical prose stays in `docs/*.md`; pages under `pages/` may pull a
heading-delimited excerpt from those files so the site cannot drift from the
source of truth.

## Build

```bash
python3 -m pip install -r docs-site/requirements.txt
python3 docs-site/generate.py
python3 -m http.server -d docs-site/_site 8080
```

`GOLAB_BASE_URL` controls the base path (default `/golab`, matching the GitHub
Pages project site). The generator writes `docs-site/_site/`, a `search.json`
index, a sitemap and a 404 page. It fails if a `_data/nav.yml` URL has no page.

## Layout

| Path | Purpose |
|---|---|
| `generate.py` | Markdown → HTML generator, nav validation, search index, sitemap. |
| `pages/*.md` | Curated topic pages with YAML front matter (`title`, `lede`, `url`, optional `source_file`/`source_heading`). |
| `_data/nav.yml` | Sidebar tree. Every URL must resolve to a page. |
| `_data/mcp-tools.yml` | The 42 MCP tools and their summaries. |
| `assets/css/site.css` | Design system: themes, layout, typography, code, search. |
| `assets/js/site.js` | Progressive enhancement: theme, drawer, search, copy, progress. |

## Content model

A page can be self-contained or include a canonical section:

```yaml
---
title: MCP server (42 tools)
lede: "…"
url: /mcp/
source_file: docs/USAGE.md
source_heading: 12. MCP server
---
```

The excerpt is appended under “From the canonical documentation”. Edit the
source document, not the generated HTML.
