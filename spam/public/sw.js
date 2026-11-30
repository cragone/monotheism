/* spam service worker: makes the app installable and lets the shell open offline.
 *
 * It deliberately never touches /api, /fed or /.well-known: those responses are
 * per-user or live data, and caching them could leak one person's feed to the
 * next person on a shared device. Only the static app shell is cached. */
const VERSION = "v1";
const SHELL = `spam-shell-${VERSION}`;
const ASSETS = `spam-assets-${VERSION}`;
const PRECACHE = ["/", "/manifest.webmanifest", "/favicon.svg", "/icons/icon-192.png", "/icons/icon-512.png", "/icons/apple-touch-icon.png"];
const MAX_ASSETS = 80;
const NETWORK_TIMEOUT_MS = 5000;

self.addEventListener("install", (event) => {
  event.waitUntil(caches.open(SHELL).then((c) => c.addAll(PRECACHE)).then(() => self.skipWaiting()));
});

self.addEventListener("activate", (event) => {
  event.waitUntil(
    (async () => {
      for (const k of await caches.keys()) if (k !== SHELL && k !== ASSETS) await caches.delete(k);
      await self.clients.claim();
    })(),
  );
});

const PASS_THROUGH = [/^\/api\//, /^\/fed\//, /^\/\.well-known\//, /^\/sw\.js$/];

async function trim(cacheName, max) {
  const cache = await caches.open(cacheName);
  const keys = await cache.keys();
  for (let i = 0; i < keys.length - max; i++) await cache.delete(keys[i]);
}

self.addEventListener("fetch", (event) => {
  const req = event.request;
  if (req.method !== "GET") return;
  const url = new URL(req.url);
  if (url.origin !== self.location.origin || PASS_THROUGH.some((re) => re.test(url.pathname))) return;

  // Page loads: network first (so a deploy shows up immediately), cached shell when offline/slow.
  if (req.mode === "navigate") {
    event.respondWith(
      (async () => {
        try {
          const res = await fetch(req, { signal: AbortSignal.timeout(NETWORK_TIMEOUT_MS) });
          if (res.ok) (await caches.open(SHELL)).put("/", res.clone());
          return res;
        } catch {
          return (await caches.match("/")) || new Response("You're offline.", { status: 503, headers: { "Content-Type": "text/plain" } });
        }
      })(),
    );
    return;
  }

  // Hashed build assets never change: cache first.
  if (url.pathname.startsWith("/assets/")) {
    event.respondWith(
      (async () => {
        const hit = await caches.match(req);
        if (hit) return hit;
        const res = await fetch(req);
        if (res.ok) {
          const cache = await caches.open(ASSETS);
          await cache.put(req, res.clone());
          trim(ASSETS, MAX_ASSETS);
        }
        return res;
      })(),
    );
    return;
  }

  // Icons, manifest, favicon: serve cached, refresh in the background.
  event.respondWith(
    (async () => {
      const cache = await caches.open(SHELL);
      const hit = await cache.match(req);
      const refresh = fetch(req).then((res) => { if (res.ok) cache.put(req, res.clone()); return res; });
      return hit || refresh;
    })(),
  );
});
