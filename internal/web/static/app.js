// Crate: tab switching on narrow screens. Everything else is htmx.
(function () {
  "use strict";
  function show(tab) {
    document.body.dataset.tab = tab;
    document.querySelectorAll(".tab").forEach(function (b) {
      b.setAttribute("aria-pressed", String(b.dataset.tab === tab));
    });
    window.scrollTo(0, 0);
  }
  document.addEventListener("click", function (e) {
    var b = e.target.closest(".tab");
    if (b) show(b.dataset.tab);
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
