// Crate's service worker: shows Web Push notifications and opens Crate when
// one is tapped. It caches nothing.
"use strict";

self.addEventListener("install", function () {
  self.skipWaiting();
});

// Crate never caches pages or assets here (the server versions its static
// URLs instead). Any cache an older worker might have left is dropped.
self.addEventListener("activate", function (event) {
  event.waitUntil(
    caches.keys()
      .then(function (keys) { return Promise.all(keys.map(function (k) { return caches.delete(k); })); })
      .catch(function () {})
      .then(function () { return self.clients.claim(); })
  );
});

self.addEventListener("push", function (event) {
  var data = {};
  if (event.data) {
    try {
      data = event.data.json();
    } catch (e) {
      data = { body: event.data.text() };
    }
  }
  var options = { body: data.body || "", data: { url: data.url || "/" } };
  if (data.icon) options.icon = data.icon;
  if (data.tag) options.tag = data.tag;
  // Every push must show a notification: iOS revokes the subscription of
  // a worker that stays silent.
  event.waitUntil(self.registration.showNotification(data.title || "Crate", options));
});

// sameOrigin keeps a click on Crate, whatever URL the payload carried.
function sameOrigin(raw) {
  try {
    var u = new URL(raw || "/", self.location.origin);
    if (u.origin === self.location.origin) return u.href;
  } catch (e) {}
  return new URL("/", self.location.origin).href;
}

self.addEventListener("notificationclick", function (event) {
  event.notification.close();
  var target = sameOrigin(event.notification.data && event.notification.data.url);
  event.waitUntil(
    self.clients.matchAll({ type: "window", includeUncontrolled: true }).then(function (list) {
      for (var i = 0; i < list.length; i++) {
        var c = list[i];
        if (new URL(c.url).origin === self.location.origin && "focus" in c) {
          return c.focus();
        }
      }
      return self.clients.openWindow(target);
    })
  );
});

// A browser that rotates its subscription tells the worker; hand the new
// one to Crate so notifications keep arriving.
self.addEventListener("pushsubscriptionchange", function (event) {
  var old = event.oldSubscription;
  var key = old && old.options && old.options.applicationServerKey;
  if (!key) return;
  event.waitUntil(
    self.registration.pushManager
      .subscribe({ userVisibleOnly: true, applicationServerKey: key })
      .then(function (sub) {
        return fetch("/api/push/subscribe", {
          method: "POST",
          credentials: "same-origin",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(sub.toJSON()),
        });
      })
  );
});
