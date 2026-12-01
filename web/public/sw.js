// Polaris app-shell service worker.
//
// Scope is the directory this file is served from, which the panel maps to
// the configured admin path — the worker never sees traffic outside it
// (except when the admin path is "/", where the explicit bypasses below
// keep API and subscription traffic untouched).
//
// Strategy, deliberately conservative for an admin panel:
//   - Navigations: network first, so a panel upgrade is picked up on the
//     next load; the cached shell is only an offline fallback.
//   - Static assets: cache first. Vite fingerprints them and the panel
//     serves them immutable, so a cache hit is never stale.
//   - API requests are never intercepted, cached or answered by the
//     worker: live data and auth must always hit the network.
const CACHE = 'polaris-shell-v1'
const SHELL_URL = './'

self.addEventListener('install', (event) => {
  event.waitUntil(
    caches.open(CACHE)
      .then((cache) => cache.add(SHELL_URL))
      .catch(() => {}) // precache is best effort; runtime fills the rest
      .then(() => self.skipWaiting()),
  )
})

self.addEventListener('activate', (event) => {
  event.waitUntil(
    caches.keys()
      .then((keys) => Promise.all(keys.filter((k) => k !== CACHE).map((k) => caches.delete(k))))
      .then(() => self.clients.claim()),
  )
})

self.addEventListener('fetch', (event) => {
  const { request } = event
  if (request.method !== 'GET') return
  const url = new URL(request.url)
  if (url.origin !== self.location.origin) return
  // Live data, auth and subscription endpoints always go to the network.
  if (url.pathname.includes('/api/') || url.pathname.includes('/sub/')) return

  if (request.mode === 'navigate') {
    event.respondWith(
      fetch(request)
        .then((response) => {
          // Keep the freshest shell (with the injected admin base) as the
          // offline fallback.
          const copy = response.clone()
          caches.open(CACHE).then((cache) => cache.put(SHELL_URL, copy)).catch(() => {})
          return response
        })
        .catch(() => caches.match(SHELL_URL)),
    )
    return
  }

  const isStatic = url.pathname.includes('/assets/')
    || /\.(?:css|js|png|jpg|jpeg|svg|webp|ico|woff2?|webmanifest)$/.test(url.pathname)
  if (!isStatic) return
  event.respondWith(
    caches.match(request).then((hit) => hit || fetch(request).then((response) => {
      if (response.ok) {
        const copy = response.clone()
        caches.open(CACHE).then((cache) => cache.put(request, copy)).catch(() => {})
      }
      return response
    })),
  )
})
