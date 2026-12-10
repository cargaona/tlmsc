// Crate: the notifications toggle. It registers the service worker,
// subscribes with the server's VAPID key and hands the subscription to
// /api/push/subscribe. On iPhone this only works in the home-screen app
// (iOS 16.4+), so Safari gets a hint instead.
(function () {
  "use strict";
  var toggle = document.getElementById("push-toggle");
  var hint = document.getElementById("push-hint");
  if (!toggle) return;

  function showHint(text) {
    if (!hint) return;
    hint.textContent = text;
    hint.hidden = false;
  }

  var ios = /iPhone|iPad|iPod/.test(navigator.userAgent) ||
    (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
  var standalone = window.navigator.standalone === true ||
    window.matchMedia("(display-mode: standalone)").matches;
  var supported = "serviceWorker" in navigator && "PushManager" in window && "Notification" in window;

  if (!supported) {
    if (ios && !standalone) {
      showHint("For notifications, add Crate to your Home Screen (Share, then Add to Home Screen) and open it from there.");
    } else {
      showHint("This browser can't show push notifications.");
    }
    return;
  }

  var busy = false;

  function setOn(on) {
    toggle.setAttribute("aria-pressed", String(on));
    toggle.textContent = on ? "Notifications on" : "Notify me";
  }

  function keyBytes(b64) {
    var s = (b64 + "===".slice((b64.length + 3) % 4)).replace(/-/g, "+").replace(/_/g, "/");
    var raw = atob(s);
    var out = new Uint8Array(raw.length);
    for (var i = 0; i < raw.length; i++) out[i] = raw.charCodeAt(i);
    return out;
  }

  function post(path, body) {
    return fetch(path, {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    }).then(function (r) {
      if (!r.ok) throw new Error("server said " + r.status);
    });
  }

  function subscribe() {
    // Ask first and straight from the tap: iOS only shows the prompt for
    // a user gesture.
    return Notification.requestPermission().then(function (perm) {
      if (perm !== "granted") {
        showHint("Notifications are blocked for Crate. Turn them on in Settings, then try again.");
        return false;
      }
      return navigator.serviceWorker.ready.then(function (reg) {
        return reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: keyBytes(toggle.dataset.key) });
      }).then(function (sub) {
        return post("/api/push/subscribe", sub.toJSON()).then(function () { return true; });
      });
    });
  }

  function unsubscribe() {
    return navigator.serviceWorker.ready.then(function (reg) {
      return reg.pushManager.getSubscription();
    }).then(function (sub) {
      if (!sub) return false;
      var endpoint = sub.endpoint;
      return sub.unsubscribe().then(function () {
        return post("/api/push/unsubscribe", { endpoint: endpoint });
      }).then(function () { return false; });
    });
  }

  toggle.addEventListener("click", function () {
    if (busy) return;
    busy = true;
    toggle.disabled = true;
    if (hint) hint.hidden = true;
    var on = toggle.getAttribute("aria-pressed") === "true";
    (on ? unsubscribe() : subscribe()).then(setOn, function () {
      showHint("Couldn't change notifications. Try again.");
    }).then(function () {
      busy = false;
      toggle.disabled = false;
    });
  });

  navigator.serviceWorker.register("/sw.js", { scope: "/" }).then(function (reg) {
    return reg.pushManager.getSubscription();
  }).then(function (sub) {
    // A subscription the browser still has is re-sent, in case the server
    // dropped it; a failure here only means the toggle shows off.
    if (sub && Notification.permission === "granted") {
      return post("/api/push/subscribe", sub.toJSON()).then(function () { return true; }, function () { return true; });
    }
    return false;
  }).then(function (on) {
    setOn(on);
    toggle.hidden = false;
  }, function () {
    showHint("Couldn't start notifications in this browser.");
  });
})();
