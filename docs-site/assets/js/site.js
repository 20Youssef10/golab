/* golab docs — progressive enhancement, no dependencies. */
(function () {
  "use strict";

  var root = document.documentElement;
  var base = root.getAttribute("data-base") || "";
  var dialog = document.getElementById("search-dialog");
  var input = document.getElementById("search-input");
  var results = document.getElementById("search-results");
  var searchIndex = null;
  var selectedIndex = -1;
  var currentResults = [];

  function $(sel, ctx) { return (ctx || document).querySelector(sel); }
  function $all(sel, ctx) { return Array.prototype.slice.call((ctx || document).querySelectorAll(sel)); }

  /* theme */
  function applyTheme(theme) {
    if (theme === "light" || theme === "dark") root.setAttribute("data-theme", theme);
    else root.removeAttribute("data-theme");
    try { localStorage.setItem("golab-docs-theme", theme); } catch (e) {}
  }
  $all("[data-theme-toggle]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var current = root.getAttribute("data-theme");
      var next = current === "dark" ? "light" : "dark";
      if (!current) {
        var prefersDark = window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches;
        next = prefersDark ? "light" : "dark";
      }
      applyTheme(next);
    });
  });

  /* mobile navigation */
  var sidebar = $("#sidebar");
  var overlay = $("[data-menu-close]");
  var menuButton = $("[data-menu-toggle]");
  function closeMenu() {
    if (!sidebar) return;
    sidebar.classList.remove("is-open");
    if (overlay) overlay.classList.remove("is-open");
    if (menuButton) menuButton.setAttribute("aria-expanded", "false");
  }
  if (menuButton && sidebar) {
    menuButton.addEventListener("click", function () {
      var open = sidebar.classList.toggle("is-open");
      if (overlay) overlay.classList.toggle("is-open", open);
      menuButton.setAttribute("aria-expanded", String(open));
    });
  }
  if (overlay) overlay.addEventListener("click", closeMenu);
  $all(".nav-item").forEach(function (link) {
    link.addEventListener("click", function () {
      if (window.matchMedia("(max-width: 900px)").matches) closeMenu();
    });
  });

  /* reading progress */
  var progressBar = $("#progress-bar");
  function updateProgress() {
    if (!progressBar) return;
    var doc = document.documentElement;
    var max = doc.scrollHeight - window.innerHeight;
    var pct = max > 0 ? Math.min(100, Math.max(0, (window.scrollY / max) * 100)) : 0;
    progressBar.style.width = pct + "%";
  }
  window.addEventListener("scroll", updateProgress, { passive: true });
  window.addEventListener("resize", updateProgress);
  updateProgress();

  /* copy buttons */
  $all(".highlight, pre").forEach(function (block) {
    if (!block.textContent.trim()) return;
    var btn = document.createElement("button");
    btn.className = "copy-button";
    btn.type = "button";
    btn.textContent = "Copy";
    btn.setAttribute("aria-label", "Copy code to clipboard");
    btn.addEventListener("click", function () {
      var text = block.textContent.replace(/^Copy$/, "").trim();
      function done(ok) {
        btn.textContent = ok ? "Copied" : "Copy";
        btn.classList.toggle("is-copied", ok);
        window.setTimeout(function () {
          btn.textContent = "Copy";
          btn.classList.remove("is-copied");
        }, 1400);
      }
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(text).then(function () { done(true); }, function () { done(false); });
      } else {
        var ta = document.createElement("textarea");
        ta.value = text;
        ta.style.position = "fixed";
        ta.style.opacity = "0";
        document.body.appendChild(ta);
        ta.select();
        try { done(document.execCommand("copy")); } catch (e) { done(false); }
        document.body.removeChild(ta);
      }
    });
    block.appendChild(btn);
  });

  /* active navigation highlight */
  var current = location.pathname.replace(/\/$/, "/") || "/";
  $all(".nav-item").forEach(function (link) {
    var href = link.getAttribute("href") || "";
    if (href.replace(/\/$/, "/") === current) link.classList.add("is-active");
  });

  /* search */
  function openSearch() {
    if (!dialog) return;
    if (typeof dialog.showModal === "function") dialog.showModal();
    else dialog.setAttribute("open", "");
    if (input) { input.value = ""; input.focus(); renderResults([]); }
  }
  function closeSearch() {
    if (!dialog) return;
    if (typeof dialog.close === "function") dialog.close();
    else dialog.removeAttribute("open");
  }
  $all("[data-search-open]").forEach(function (btn) {
    btn.addEventListener("click", openSearch);
  });
  if (dialog) {
    dialog.addEventListener("click", function (e) {
      if (e.target === dialog) closeSearch();
    });
    dialog.addEventListener("close", function () { selectedIndex = -1; });
  }
  document.addEventListener("keydown", function (e) {
    var key = e.key.toLowerCase();
    if ((e.ctrlKey || e.metaKey) && key === "k") {
      e.preventDefault();
      openSearch();
      return;
    }
    if (e.key === "Escape") {
      if (dialog && dialog.open) closeSearch();
      closeMenu();
      return;
    }
    if (!dialog || !dialog.open) return;
    if (e.key === "ArrowDown") {
      e.preventDefault();
      selectedIndex = Math.min(currentResults.length - 1, selectedIndex + 1);
      paintSelection();
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      selectedIndex = Math.max(0, selectedIndex - 1);
      paintSelection();
    } else if (e.key === "Enter" && selectedIndex >= 0 && currentResults[selectedIndex]) {
      e.preventDefault();
      location.href = currentResults[selectedIndex].url;
    }
  });

  function normalize(value) {
    return (value || "").toLowerCase().replace(/[^a-z0-9_.-]+/g, " ").replace(/\s+/g, " ").trim();
  }
  function score(item, query) {
    var title = normalize(item.title);
    var text = normalize(item.text);
    var q = normalize(query);
    if (!q) return 0;
    var terms = q.split(" ");
    var total = 0;
    terms.forEach(function (term) {
      if (!term) return;
      if (title === term) total += 100;
      else if (title.indexOf(term) === 0) total += 60;
      else if (title.indexOf(term) >= 0) total += 40;
      if (text.indexOf(term) >= 0) total += 12;
      if (item.url.indexOf(term) >= 0) total += 8;
    });
    return total;
  }
  function snippet(item, query) {
    var text = item.text || "";
    var q = normalize(query).split(" ")[0];
    var idx = q ? text.toLowerCase().indexOf(q) : -1;
    if (idx < 0) return text.slice(0, 150);
    var start = Math.max(0, idx - 55);
    var end = Math.min(text.length, idx + 110);
    return (start > 0 ? "…" : "") + text.slice(start, end) + (end < text.length ? "…" : "");
  }
  function renderResults(items) {
    currentResults = items;
    selectedIndex = items.length ? 0 : -1;
    if (!results) return;
    if (!items.length) {
      results.innerHTML = '<div class="search-empty">No results. Try “mcp”, “detach”, “secret” or “gpu”.</div>';
      return;
    }
    results.innerHTML = items.map(function (item, i) {
      return '<a class="search-result' + (i === selectedIndex ? " is-selected" : "") + '" href="' + item.url + '" role="option">' +
        "<strong>" + escapeHtml(item.title) + "</strong>" +
        "<span>" + escapeHtml(snippet(item, input ? input.value : "")) + "</span></a>";
    }).join("");
    $all(".search-result", results).forEach(function (el, i) {
      el.addEventListener("mouseenter", function () { selectedIndex = i; paintSelection(); });
      el.addEventListener("click", function () { closeSearch(); });
    });
  }
  function paintSelection() {
    $all(".search-result", results).forEach(function (el, i) {
      el.classList.toggle("is-selected", i === selectedIndex);
    });
    var sel = $all(".search-result", results)[selectedIndex];
    if (sel && sel.scrollIntoView) sel.scrollIntoView({ block: "nearest" });
  }
  function escapeHtml(value) {
    return String(value).replace(/[&<>"']/g, function (c) {
      return { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c];
    });
  }
  function loadIndex() {
    if (searchIndex) return Promise.resolve(searchIndex);
    return fetch(base + "/search.json").then(function (r) { return r.json(); }).then(function (data) {
      searchIndex = data;
      return data;
    }).catch(function () { return []; });
  }
  if (input) {
    var timer = null;
    input.addEventListener("input", function () {
      window.clearTimeout(timer);
      timer = window.setTimeout(function () {
        var q = input.value.trim();
        if (!q) { renderResults([]); return; }
        loadIndex().then(function (data) {
          var ranked = data.map(function (item) {
            return { item: item, score: score(item, q) };
          }).filter(function (x) { return x.score > 0; })
            .sort(function (a, b) { return b.score - a.score; })
            .slice(0, 12)
            .map(function (x) { return x.item; });
          renderResults(ranked);
        });
      }, 90);
    });
  }

  /* external links */
  $all('a[href^="http"]').forEach(function (link) {
    if (link.hostname && link.hostname !== location.hostname) {
      link.setAttribute("target", "_blank");
      link.setAttribute("rel", "noreferrer");
    }
  });
})();
