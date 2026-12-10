// Crate: switching views and the banner. The nav links are real URLs
// (/, /search?q=, /inbox, /queue, /ask) that the server renders on their
// own; with JavaScript they switch the view in place and push the URL, so
// search results survive a trip to the inbox and Back works. Everything
// else is htmx.
(function () {
  "use strict";
  var tabs = ["search", "inbox", "queue", "ask"];

  function tabFor(path) {
    var t = path.replace(/^\/+/, "").split("/")[0];
    return tabs.indexOf(t) >= 0 ? t : "search";
  }

  function searchLink() {
    return document.querySelector('.nav-link[data-tab="search"]');
  }

  // show switches the view; the server already rendered every one.
  function show(tab) {
    if (!document.querySelector(".view-" + tab)) tab = "search";
    var was = document.body.dataset.tab;
    document.body.dataset.tab = tab;
    document.querySelectorAll(".nav-link").forEach(function (a) {
      if (a.dataset.tab === tab) a.setAttribute("aria-current", "page");
      else a.removeAttribute("aria-current");
    });
    if (was !== tab) window.scrollTo(0, 0);
    if (!window.htmx) return;
    // Opening the inbox or queue fetches it fresh.
    if (tab === "inbox") window.htmx.trigger(document.body, "inbox-open");
    if (tab === "queue" && was !== "queue") window.htmx.trigger(document.body, "queue-changed");
  }

  document.addEventListener("click", function (e) {
    var a = e.target.closest(".nav-link");
    if (!a || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    var href = a.getAttribute("href");
    if (location.pathname + location.search !== href) {
      history.pushState({ crateTab: a.dataset.tab }, "", href);
    }
    show(a.dataset.tab);
  });

  // Back and Forward between views; htmx restores its own search entries
  // and fires htmx:historyRestore, handled the same way.
  window.addEventListener("popstate", function () { show(tabFor(location.pathname)); });
  document.addEventListener("htmx:historyRestore", function () { show(tabFor(location.pathname)); });

  // The Search link goes back to the last search.
  document.addEventListener("htmx:pushedIntoHistory", function (e) {
    var link = searchLink();
    if (link && e.detail && e.detail.path) link.setAttribute("href", e.detail.path);
  });

  // A new search always lands on the results.
  document.addEventListener("submit", function (e) {
    if (e.target.matches(".search")) {
      show("search");
      var q = e.target.querySelector("input[name=q]");
      if (q) q.blur();
    }
  });

  // The source banner can be hidden for the session. Its key names the
  // problems, so a new or changed one shows again.
  var dismissKey = "crate.banner.dismissed";
  function storedDismissal() {
    try { return sessionStorage.getItem(dismissKey); } catch (e) { return null; }
  }
  function applyBanner() {
    var b = document.getElementById("source-banner");
    if (b && b.dataset.key && storedDismissal() === b.dataset.key) b.hidden = true;
  }
  document.addEventListener("click", function (e) {
    if (!e.target.closest(".banner-dismiss")) return;
    var b = document.getElementById("source-banner");
    if (!b) return;
    try { sessionStorage.setItem(dismissKey, b.dataset.key || ""); } catch (err) { /* private mode */ }
    b.hidden = true;
  });
  document.addEventListener("htmx:afterSettle", applyBanner);
  applyBanner();
})();
