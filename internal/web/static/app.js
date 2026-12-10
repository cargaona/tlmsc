// Crate: tab switching (the bottom tabs on narrow screens, the Inbox
// button on wide ones). Everything else is htmx.
(function () {
  "use strict";
  function show(tab) {
    document.body.dataset.tab = tab;
    document.querySelectorAll(".tab, .nav-inbox, .nav-ask").forEach(function (b) {
      b.setAttribute("aria-pressed", String(b.dataset.tab === tab));
    });
    window.scrollTo(0, 0);
    // Opening the inbox fetches it fresh.
    if (tab === "inbox" && window.htmx) window.htmx.trigger(document.body, "inbox-open");
  }
  document.addEventListener("click", function (e) {
    var b = e.target.closest(".tab");
    if (b) show(b.dataset.tab);
    // The wide-screen Inbox button toggles back to the search results.
    var n = e.target.closest(".nav-inbox");
    if (n) show(document.body.dataset.tab === "inbox" ? "search" : "inbox");
    var a = e.target.closest(".nav-ask");
    if (a) show(document.body.dataset.tab === "ask" ? "search" : "ask");
  });
  // A new search always lands on the results.
  document.addEventListener("submit", function (e) {
    if (e.target.matches(".search")) {
      show("search");
      var q = e.target.querySelector("input[name=q]");
      if (q) q.blur();
    }
  });
})();
