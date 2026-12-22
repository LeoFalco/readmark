// hx.js: the panel's whole script, so nothing loads from a CDN.
// An element with hx-get="/path" and hx-trigger="every Ns" is replaced by the HTML that GET /path
// answers, every N seconds (attribute names as in htmx). A 401 means the session ended: the page
// reloads, which sends the browser to the login.
(function () {
  "use strict";

  function interval(el) {
    var m = /every\s+(\d+(?:\.\d+)?)s/.exec(el.getAttribute("hx-trigger") || "");
    return m ? parseFloat(m[1]) * 1000 : 0;
  }

  function poll(el) {
    var every = interval(el);
    if (!every) return;
    setTimeout(function () {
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
