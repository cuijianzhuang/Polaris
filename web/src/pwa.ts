import { BASE } from './api'

// Registers the app-shell service worker (web/public/sw.js). The worker is
// served from the admin base, so its scope follows the configured admin
// path, including secret prefixes. Registration is best effort: on plain
// HTTP (service workers need a secure context) or in dev it silently does
// nothing and the panel works as a plain web app.
export function registerServiceWorker(): void {
  if (!import.meta.env.PROD || !('serviceWorker' in navigator)) return
  window.addEventListener('load', () => {
    navigator.serviceWorker.register(BASE + 'sw.js', { scope: BASE }).catch(() => {})
  })
}
