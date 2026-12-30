// today-sw.js — the installed app's only offline behavior: show our own
// "can't be reached" page instead of the browser's, for Today alone.
//
// Deliberately minimal. This worker caches nothing but itself, the offline
// page and the one icon it uses. Every other request, including the Today
// page itself and every API call, goes straight to the network and is
// never read from or written to a cache. There is no runtime cache of page
// data or a signed-in answer: a cleared network looks the same as a signed-
// out one here.
const CACHE = "today-offline-v1";
const OFFLINE_URL = "offline.html";
const PRECACHE = [OFFLINE_URL, "assets/today-house-180.png"];

self.addEventListener("install", (event) => {
  event.waitUntil(
    caches.open(CACHE).then((cache) => cache.addAll(PRECACHE)).then(() => self.skipWaiting())
  );
});

self.addEventListener("activate", (event) => {
  event.waitUntil(
    caches.keys()
      .then((names) => Promise.all(names.filter((n) => n !== CACHE).map((n) => caches.delete(n))))
      .then(() => self.clients.claim())
  );
});

self.addEventListener("fetch", (event) => {
  if (event.request.mode !== "navigate") return; // everything else: network, uncached
  event.respondWith(
    fetch(event.request).catch(() => caches.open(CACHE).then((cache) => cache.match(OFFLINE_URL)))
  );
});
