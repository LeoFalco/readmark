// hx.js: the small subset of htmx the panel uses, written for the hub so nothing loads from a CDN.
// An element with hx-get="/path", hx-trigger="every Ns" and hx-swap="outerHTML" is replaced by
// the HTML that GET /path answers, every N seconds. The attributes follow htmx, so the real htmx
// can replace this file without changing the templates.
(function () {
  "use strict";

  function interval(el) {
    var m = /every\s+(\d+(?:\.\d+)?)(ms|s)/.exec(el.getAttribute("hx-trigger") || "");
    if (!m) return 0;
    var n = parseFloat(m[1]);
    return m[2] === "s" ? n * 1000 : n;
  }

  function poll(el) {
    var every = interval(el);
    if (!every) return;
    var timer = setTimeout(function () {
      if (!document.body.contains(el)) return;
      if (document.hidden) { poll(el); return; }
      fetch(el.getAttribute("hx-get"), {
        credentials: "same-origin",
        headers: { "HX-Request": "true" }
      }).then(function (resp) {
        if (resp.status === 401) { window.location.reload(); return null; }
        return resp.ok ? resp.text() : null;
      }).then(function (html) {
        if (html === null || html === undefined) { poll(el); return; }
        var tpl = document.createElement("template");
        tpl.innerHTML = html.trim();
        var next = tpl.content.firstElementChild;
        if (!next) { poll(el); return; }
        el.replaceWith(next);
        poll(next);
      }).catch(function () { poll(el); });
    }, every);
    return timer;
  }

  document.addEventListener("DOMContentLoaded", function () {
    document.querySelectorAll("[hx-get][hx-trigger]").forEach(poll);
  });
  // A form with data-confirm asks before it is sent.
  document.addEventListener("submit", function (e) {
    var q = e.target.getAttribute && e.target.getAttribute("data-confirm");
    if (q && !window.confirm(q)) e.preventDefault();
  });
  // A button with data-copy="id" copies the text of that element and says so for a moment.
  document.addEventListener("click", function (e) {
    var b = e.target.closest ? e.target.closest("[data-copy]") : null;
    var el = b && document.getElementById(b.getAttribute("data-copy"));
    if (!el || !navigator.clipboard) return;
    navigator.clipboard.writeText(el.textContent).then(function () {
      var label = b.textContent;
      b.textContent = "Copied";
      setTimeout(function () { b.textContent = label; }, 1500);
    });
  });
})();
