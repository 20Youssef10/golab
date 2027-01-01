#!/usr/bin/env python3
"""Build the golab documentation site.

This is a deliberately small static generator: no Jekyll, no framework, no
third-party JavaScript. It reads the curated pages under pages/, optionally
appends a section extracted from the canonical docs/*.md prose, and writes a
self-contained site to _site/.

Local preview:
    python3 -m http.server -d docs-site/_site 8080
"""

from __future__ import annotations

import html
import json
import os
import re
import shutil
import sys
from pathlib import Path

import markdown
import yaml
from pygments.formatters import HtmlFormatter

ROOT = Path(__file__).resolve().parent
REPO = ROOT.parent
PAGES = ROOT / "pages"
OUT = ROOT / "_site"
BASE_URL = os.environ.get("GOLAB_BASE_URL", "/golab").rstrip("/")
SITE_TITLE = "golab docs"
SITE_DESCRIPTION = (
    "Documentation for golab, the unofficial single-binary Go port of the "
    "Google Colab CLI."
)

MD = markdown.Markdown(
    extensions=[
        "extra",
        "admonition",
        "codehilite",
        "sane_lists",
        "toc",
        "attr_list",
        "md_in_html",
    ],
    extension_configs={
        "codehilite": {
            "guess_lang": False,
            "linenums": False,
            "css_class": "highlight",
            "pygments_style": "material",
        },
        "toc": {"permalink": True, "toc_depth": "2-3"},
    },
)


def read_front_matter(path: Path) -> tuple[dict, str]:
    text = path.read_text(encoding="utf-8")
    if not text.startswith("---"):
        return {}, text
    _, fm, body = text.split("---", 2)
    return yaml.safe_load(fm) or {}, body.lstrip("\n")


def extract_section(doc: Path, heading: str | None) -> str:
    """Return the section of a markdown doc starting at heading.

    A heading match is a prefix match on the heading text (after stripping
    leading #'s and numbering whitespace). The section ends before the next
    heading of the same or higher level.
    """
    text = doc.read_text(encoding="utf-8")
    if not heading or heading.lower() in {"whole document", "whole file"}:
        return text
    lines = text.splitlines()
    start = None
    level = 0
    for i, line in enumerate(lines):
        m = re.match(r"^(#{1,6})\s+(.*)$", line)
        if not m:
            continue
        if m.group(2).strip().startswith(heading.strip()):
            start = i
            level = len(m.group(1))
            break
    if start is None:
        return ""
    out: list[str] = []
    for line in lines[start:]:
        m = re.match(r"^(#{1,6})\s+", line)
        if m and len(m.group(1)) <= level and out:
            break
        out.append(line)
    return "\n".join(out).strip()


def strip_html(value: str) -> str:
    value = re.sub(r"<script.*?</script>", " ", value, flags=re.S)
    value = re.sub(r"<style.*?</style>", " ", value, flags=re.S)
    value = re.sub(r"<[^>]+>", " ", value)
    value = html.unescape(value)
    return re.sub(r"\s+", " ", value).strip()


def relative_url(path: str) -> str:
    return f"{BASE_URL}/{path.lstrip('/')}"


def load_nav() -> list[dict]:
    nav = yaml.safe_load((ROOT / "_data" / "nav.yml").read_text(encoding="utf-8"))
    for group in nav:
        for item in group.get("items", []):
            item["url"] = item["url"] or "/"
    return nav


def nav_html(nav: list[dict], current: str) -> str:
    parts = ['<nav class="nav" aria-label="Documentation">']
    for group in nav:
        parts.append('<div class="nav-group">')
        parts.append(f'<p class="nav-group-title">{html.escape(group["title"])}</p>')
        for item in group.get("items", []):
            active = " is-active" if item["url"] == current else ""
            # Built outside the f-string on purpose: reusing the f-string's own
            # quote character inside its expression needs Python 3.12 (PEP 701)
            # and is a SyntaxError on 3.11.
            aria_current = ' aria-current="page"' if active else ""
            parts.append(
                f'<a class="nav-item{active}" href="{html.escape(relative_url(item["url"]))}"'
                f"{aria_current}>"
                f"{html.escape(item['title'])}</a>"
            )
        parts.append("</div>")
    parts.append("</nav>")
    return "\n".join(parts)


def breadcrumbs(nav: list[dict], current: str, title: str) -> str:
    group_title = "Docs"
    for group in nav:
        if any(item["url"] == current for item in group.get("items", [])):
            group_title = group["title"]
            break
    return (
        '<nav class="breadcrumbs" aria-label="Breadcrumb">'
        f'<a href="{relative_url("/")}">Home</a>'
        f'<span aria-hidden="true">/</span><span>{html.escape(group_title)}</span>'
        f'<span aria-hidden="true">/</span><span aria-current="page">{html.escape(title)}</span>'
        "</nav>"
    )


def edit_url(source_file: str | None) -> str | None:
    if not source_file:
        return None
    return f"https://github.com/20Youssef10/golab/edit/main/{source_file}"


def render_page(path: Path, nav: list[dict]) -> dict:
    fm, body = read_front_matter(path)
    MD.reset()
    title = fm.get("title") or path.stem.replace("-", " ").title()
    url = fm.get("url") or fm.get("permalink") or f"/{path.stem}/"
    if url != "/" and not url.endswith("/"):
        url += "/"
    if url != "/":
        url = "/" + url.lstrip("/")

    source_file = fm.get("source_file")
    source_heading = fm.get("source_heading") or fm.get("source_section")
    excerpt = ""
    if source_file:
        doc = REPO / source_file
        if doc.exists():
            excerpt = extract_section(doc, source_heading)
            if excerpt:
                body = (
                    body.rstrip()
                    + '\n\n<h2 class="canonical-heading">From the canonical documentation</h2>\n\n'
                    + excerpt
                )

    content = MD.convert(body)
    toc = MD.toc
    text = strip_html(content)
    return {
        "title": title,
        "lede": fm.get("lede", ""),
        "url": url,
        "content": content,
        "toc": toc,
        "text": text,
        "source_file": source_file,
        "nav": nav,
        "fm": fm,
    }


def page_html(page: dict, nav: list[dict]) -> str:
    title = page["title"]
    canonical = page["url"]
    lede = f'<p class="lede">{html.escape(page["lede"])}</p>' if page["lede"] else ""
    source = ""
    if page["source_file"]:
        edit = edit_url(page["source_file"])
        source = (
            '<aside class="source-note">'
            f'<span class="source-note-label">Canonical source</span>'
            f"<code>{html.escape(page['source_file'])}</code>"
            + (
                f' · <a href="{edit}" target="_blank" rel="noreferrer">Edit on GitHub</a>'
                if edit
                else ""
            )
            + "</aside>"
        )
    toc = (
        f'<aside class="toc" aria-label="On this page">{page["toc"]}</aside>'
        if page["toc"]
        else ""
    )
    return f"""<!doctype html>
<html lang="en" data-base="{html.escape(BASE_URL)}">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <meta name="color-scheme" content="light dark">
  <title>{html.escape(title)} · {SITE_TITLE}</title>
  <meta name="description" content="{html.escape(strip_html(page["lede"] or page["text"])[:180])}">
  <link rel="icon" href="{relative_url("assets/favicon.svg")}" type="image/svg+xml">
  <link rel="stylesheet" href="{relative_url("assets/css/site.css")}">
  <script>
    (function () {{
      try {{
        var t = localStorage.getItem('golab-docs-theme');
        if (t === 'light' || t === 'dark') document.documentElement.setAttribute('data-theme', t);
      }} catch (e) {{}}
    }})();
  </script>
</head>
<body>
  <a class="skip-link" href="#main">Skip to content</a>
  <div class="progress" aria-hidden="true"><span id="progress-bar"></span></div>
  <header class="site-header">
    <a class="brand" href="{relative_url("/")}">
      <img class="brand-mark" src="{relative_url("assets/favicon.svg")}" alt="" aria-hidden="true">
      <span class="brand-text">golab<span class="brand-dot">.</span><span class="brand-sub">docs</span></span>
    </a>
    <button class="search-trigger" type="button" data-search-open aria-label="Search documentation">
      <span class="search-icon" aria-hidden="true"></span><span class="search-label">Search</span><kbd>Ctrl K</kbd>
    </button>
    <div class="header-actions">
      <a class="header-link" href="https://github.com/20Youssef10/golab" target="_blank" rel="noreferrer">GitHub</a>
      <button class="icon-button" type="button" data-theme-toggle aria-label="Toggle theme" title="Toggle theme">
        <span class="theme-icon" aria-hidden="true"></span>
      </button>
      <button class="icon-button menu-button" type="button" data-menu-toggle aria-label="Toggle navigation" aria-expanded="false">
        <span class="menu-icon" aria-hidden="true"></span>
      </button>
    </div>
  </header>
  <div class="shell">
    <div class="sidebar-overlay" data-menu-close></div>
    <aside class="sidebar" id="sidebar">
      {nav_html(nav, canonical)}
      <div class="sidebar-foot">
        <span class="status-dot" aria-hidden="true"></span>
        <span>46 MCP tools</span>
      </div>
    </aside>
    <main id="main" class="content" tabindex="-1">
      {breadcrumbs(nav, canonical, title)}
      <article class="prose">
        <h1>{html.escape(title)}</h1>
        {lede}
        {source}
        {page["content"]}
      </article>
      {toc}
      <footer class="site-footer">
        <p>Unofficial Go port of Google Colab's CLI. Not affiliated with Google LLC.</p>
        <p><a href="https://github.com/20Youssef10/golab">Source</a> · <a href="https://github.com/20Youssef10/golab/releases">Releases</a> · <a href="https://github.com/20Youssef10/golab/security/advisories/new">Report a vulnerability</a></p>
      </footer>
    </main>
  </div>
  <dialog class="search-dialog" id="search-dialog" aria-label="Search documentation">
    <div class="search-box">
      <span class="search-icon" aria-hidden="true"></span>
      <input id="search-input" type="search" placeholder="Search commands, flags, MCP tools…" autocomplete="off" spellcheck="false" aria-label="Search documentation">
      <kbd>Esc</kbd>
    </div>
    <div class="search-results" id="search-results" role="listbox" aria-label="Search results"></div>
  </dialog>
  <script src="{relative_url("assets/js/site.js")}" defer></script>
</body>
</html>
"""


def search_index(pages: list[dict]) -> list[dict]:
    out = []
    for page in pages:
        out.append(
            {
                "title": page["title"],
                "url": page["url"],
                "text": page["text"][:12000],
            }
        )
    return out


def main() -> int:
    if OUT.exists():
        shutil.rmtree(OUT)
    OUT.mkdir(parents=True)
    shutil.copytree(ROOT / "assets", OUT / "assets")

    nav = load_nav()
    pages = [render_page(p, nav) for p in sorted(PAGES.glob("*.md"))]
    pages.sort(key=lambda p: (p["url"] != "/", p["url"]))

    # Validate that every nav URL resolves to a page.
    urls = {p["url"] for p in pages}
    missing = [
        item["url"]
        for group in nav
        for item in group.get("items", [])
        if item["url"] not in urls
    ]
    if missing:
        print(f"nav error: no page for {missing}", file=sys.stderr)
        return 1

    for page in pages:
        if page["url"] == "/":
            target = OUT / "index.html"
        else:
            target = OUT / page["url"].strip("/") / "index.html"
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(page_html(page, nav), encoding="utf-8")

    (OUT / "search.json").write_text(
        json.dumps(search_index(pages), ensure_ascii=False), encoding="utf-8"
    )
    (OUT / "robots.txt").write_text(
        f"User-agent: *\nAllow: /\nSitemap: https://20youssef10.github.io{BASE_URL}/sitemap.xml\n",
        encoding="utf-8",
    )
    (OUT / "sitemap.xml").write_text(
        '<?xml version="1.0" encoding="UTF-8"?>\n'
        '<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">\n'
        + "".join(
            f"  <url><loc>https://20youssef10.github.io{BASE_URL}{p['url']}</loc></url>\n"
            for p in pages
        )
        + "</urlset>\n",
        encoding="utf-8",
    )
    (OUT / "404.html").write_text(
        page_html(
            {
                "title": "Page not found",
                "lede": "The page you were looking for does not exist.",
                "url": "/404/",
                "content": "<p>Use the search or the navigation to find what you need.</p>",
                "toc": "",
                "text": "",
                "source_file": "",
                "fm": {},
            },
            nav,
        ),
        encoding="utf-8",
    )
    print(f"built {len(pages)} pages into {OUT}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
