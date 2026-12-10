// Crate Ask: posts a question and reads the answer as a server-sent event
// stream from the same response. Model text is only ever set with
// textContent; the one piece of HTML ("actions") is rendered and escaped by
// the server's templates, and its buttons go through htmx to the UI's own
// routes, so a write only happens when Charlie taps.
(function () {
  "use strict";
  var form = document.getElementById("ask-form");
  if (!form) return;
  var log = document.getElementById("ask-log");
  var input = form.querySelector("textarea");
  var submit = form.querySelector("button[type=submit]");
  var hint = log.querySelector(".ask-hint");
  var busy = false;

  function el(tag, cls, text) {
    var e = document.createElement(tag);
    e.className = cls;
    if (text) e.textContent = text;
    return e;
  }

  // The log scrolls inside the view; the form stays pinned under it.
  function scroll() {
    log.scrollTop = log.scrollHeight;
  }

  // readEvents parses an event stream, calling on(event, data) per event.
  function readEvents(body, on) {
    var reader = body.getReader();
    var decoder = new TextDecoder();
    var buf = "";
    function dispatch(block) {
      var event = "message", data = [];
      block.split("\n").forEach(function (line) {
        line = line.replace(/\r$/, "");
        if (line.indexOf("event:") === 0) event = line.slice(6).trim();
        else if (line.indexOf("data:") === 0) data.push(line.slice(5).replace(/^ /, ""));
      });
      if (!data.length) return;
      var parsed;
      try { parsed = JSON.parse(data.join("\n")); } catch (e) { return; }
      on(event, parsed);
    }
    function pump() {
      return reader.read().then(function (r) {
        if (r.done) {
          if (buf.trim()) dispatch(buf);
          return;
        }
        buf += decoder.decode(r.value, { stream: true });
        var i;
        while ((i = buf.indexOf("\n\n")) >= 0) {
          dispatch(buf.slice(0, i));
          buf = buf.slice(i + 2);
        }
        return pump();
      });
    }
    return pump();
  }

  function ask(q) {
    busy = true;
    submit.disabled = true;
    if (hint) hint.hidden = true;
    log.appendChild(el("div", "ask-msg user", q));
    var bot = el("div", "ask-msg bot");
    var text = el("p", "ask-text");
    var waiting = el("p", "ask-status", "Thinking…");
    bot.appendChild(text);
    bot.appendChild(waiting);
    log.appendChild(bot);
    scroll();

    function line(cls, msg) {
      bot.insertBefore(el("p", cls, msg), waiting.parentNode ? waiting : null);
    }

    var body = new URLSearchParams();
    body.set("q", q);
    fetch("/ask", { method: "POST", body: body, credentials: "same-origin", headers: { Accept: "text/event-stream" } })
      .then(function (res) {
        if (res.redirected && res.url.indexOf("/login") >= 0) {
          window.location.href = "/login?next=%2Fask";
          return;
        }
        var type = res.headers.get("Content-Type") || "";
        if (!res.ok || type.indexOf("text/event-stream") !== 0 || !res.body) throw new Error("bad response");
        return readEvents(res.body, function (event, data) {
          switch (event) {
            case "text":
              text.appendChild(document.createTextNode(data.text || ""));
              break;
            case "status":
              line("ask-status", data.text);
              // Text after a lookup goes in a new paragraph.
              text = el("p", "ask-text");
              bot.insertBefore(text, waiting.parentNode ? waiting : null);
              waiting.textContent = "Thinking…";
              break;
            case "actions":
              var box = el("div", "ask-extra");
              // Server-rendered with html/template: every value is escaped.
              box.innerHTML = data.html || "";
              bot.appendChild(box);
              if (window.htmx) window.htmx.process(box);
              break;
            case "error":
              line("ask-error", data.text);
              break;
          }
          scroll();
        });
      })
      .catch(function () {
        line("ask-error", "Couldn't get an answer. Try again.");
      })
      .finally(function () {
        if (waiting.parentNode) waiting.remove();
        bot.querySelectorAll(".ask-text").forEach(function (p) {
          if (!p.textContent) p.remove();
        });
        busy = false;
        submit.disabled = false;
        scroll();
      });
  }

  form.addEventListener("submit", function (e) {
    e.preventDefault();
    var q = input.value.trim();
    if (!q || busy) return;
    input.value = "";
    ask(q);
  });

  // Enter sends, Shift+Enter starts a new line.
  input.addEventListener("keydown", function (e) {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      if (form.requestSubmit) form.requestSubmit();
      else form.dispatchEvent(new Event("submit", { cancelable: true }));
    }
  });

  document.getElementById("ask-reset").addEventListener("click", function () {
    if (busy) return;
    fetch("/ask/reset", { method: "POST", credentials: "same-origin" }).finally(function () {
      log.querySelectorAll(".ask-msg").forEach(function (m) { m.remove(); });
      if (hint) hint.hidden = false;
      input.focus();
    });
  });

  // A tapped cancel or inbox button says how it went; Get swaps in its
  // own state from the server.
  document.body.addEventListener("htmx:afterRequest", function (e) {
    var b = e.detail.elt;
    if (!b || !b.matches || !b.matches("button.ask-action")) return;
    if (e.detail.successful) {
      b.textContent = "Sent ✓";
      // After htmx has re-enabled it (hx-disabled-elt), keep it off.
      setTimeout(function () { b.disabled = true; }, 0);
      if (window.htmx) {
        window.htmx.trigger(document.body, "queue-changed");
        window.htmx.trigger(document.body, "inbox-open");
      }
    } else {
      b.textContent = "Failed, tap to retry";
    }
  });
})();
