// REST client. The panel injects window.__POLARIS_BASE__ (the secret admin
// path) into index.html; the API lives at <base>api/v1.
import { tr } from './i18n'

declare global {
  interface Window {
    __POLARIS_BASE__?: string
    // Inlined by serveIndex (see internal/panel/router.go); undefined when
    // served by the vite dev server, where Login falls back to GET /info.
    __POLARIS_LOGIN__?: { passkeyLogin?: boolean; githubLogin?: boolean; telegramLogin?: boolean; memberMailLogin?: boolean; memberPasswordLogin?: boolean; memberPasswordRegister?: boolean; memberMailRegister?: boolean; memberGithubLogin?: boolean; memberPasskeyLogin?: boolean; memberSSOLogin?: boolean; sso?: { id: string; name: string }[] }
  }
}

export const BASE = (window.__POLARIS_BASE__ ?? '/').replace(/\/?$/, '/')
export const LOGIN_INFO = window.__POLARIS_LOGIN__
export const API = BASE + 'api/v1'

const TOKEN_KEY = 'polaris.token'

export function getToken(): string | null {
  try { return localStorage.getItem(TOKEN_KEY) } catch { return null }
}
export function setToken(t: string | null) {
  try { t ? localStorage.setItem(TOKEN_KEY, t) : localStorage.removeItem(TOKEN_KEY) } catch { /* private mode */ }
}

// isRecord narrows unknown JSON into an object for safe field access.
export const isRecord = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null

export class ApiError extends Error {
  status: number
  data: Record<string, unknown> | null
  constructor(status: number, message: string, data?: unknown) {
    super(tr(message))
    this.status = status
    this.data = isRecord(data) ? data : null
  }
}

let onUnauthorized: () => void = () => {}
export function setUnauthorizedHandler(fn: () => void) { onUnauthorized = fn }

// Sensitive actions answer 403 {sudoRequired} until the admin re-verifies;
// the handler (App) asks for the password / code and resolves true once the
// session is re-verified, and the request is sent again.
let onSudo: (() => Promise<boolean>) | null = null
export function setSudoHandler(fn: () => Promise<boolean>) { onSudo = fn }
const needsSudo = (e: unknown) => e instanceof ApiError && e.status === 403 && e.data?.sudoRequired === true

// In-flight request count, for the top progress bar.
let inflight = 0
const listeners = new Set<(n: number) => void>()
export function onInflight(fn: (n: number) => void) { listeners.add(fn); return () => { listeners.delete(fn) } }
function track(d: number) { inflight += d; listeners.forEach((l) => l(inflight)) }

export async function api<T = any>(method: string, path: string, body?: unknown, extraHeaders: Record<string, string> = {}, signal?: AbortSignal): Promise<T> {
  track(1)
  try {
    try { return await request<T>(method, path, body, extraHeaders, signal) } catch (e) {
      if (needsSudo(e) && onSudo && await onSudo()) return await request<T>(method, path, body, extraHeaders, signal)
      throw e
    }
  } finally { track(-1) }
}

async function request<T>(method: string, path: string, body?: unknown, extraHeaders: Record<string, string> = {}, signal?: AbortSignal): Promise<T> {
  const headers: Record<string, string> = { ...extraHeaders }
  const tok = getToken()
  if (tok) headers['Authorization'] = 'Bearer ' + tok
  if (body !== undefined) headers['Content-Type'] = body instanceof Blob ? 'application/octet-stream' : 'application/json'
  const resp = await fetch(API + path, { method, headers, signal, body: body === undefined ? undefined : body instanceof Blob ? body : JSON.stringify(body) })
  if (resp.status === 204) return undefined as T
  const text = await resp.text()
  let data: unknown = undefined
  try { data = text ? JSON.parse(text) : undefined } catch { data = text }
  if (!resp.ok) {
    if (resp.status === 401 && !path.startsWith('/auth/login') && !path.startsWith('/auth/passkeys/login/') && !path.startsWith('/auth/passkeys/any/') && !path.startsWith('/auth/member/') && path !== '/auth/account-recovery') onUnauthorized()
    const message = isRecord(data) && typeof data.error === 'string' && data.error ? data.error : resp.statusText
    throw new ApiError(resp.status, message, data)
  }
  return data as T
}

export const get = <T = any>(p: string, signal?: AbortSignal) => api<T>('GET', p, undefined, {}, signal)
export const post = <T = any>(p: string, b?: unknown) => api<T>('POST', p, b ?? {})
export const put = <T = any>(p: string, b?: unknown) => api<T>('PUT', p, b ?? {})
export const del = <T = any>(p: string, b?: unknown) => api<T>('DELETE', p, b)

// wsURL builds the realtime endpoint URL (token passed as query parameter).
export function wsURL(): string {
  const u = new URL(API + '/ws', location.href)
  u.protocol = u.protocol === 'https:' ? 'wss:' : 'ws:'
  u.searchParams.set('token', getToken() ?? '')
  return u.toString()
}

// The GitHub sign-in round trip comes back with its result in the URL
// fragment (never sent to the server). Read it once and clear the address bar.
export type OAuthResult = { token?: string; user?: string; error?: string; ticket?: string; bound?: string; ssoBound?: string; tg?: string; bindTicket?: string; ssoBindTicket?: string; regPending?: string; suggest?: string }
let oauthResult: OAuthResult | null = null
export function takeOAuthResult(): OAuthResult {
  if (oauthResult === null) {
    const h = new URLSearchParams(location.hash.replace(/^#/, ''))
    oauthResult = { token: h.get('token') ?? undefined, user: h.get('user') ?? undefined, error: h.get('gh_error') ?? undefined,
      ticket: h.get('gh_ticket') ?? undefined, bound: h.get('gh_bound') ?? undefined, ssoBound: h.get('sso_bound') ?? undefined, tg: h.get('tg') ?? undefined,
      bindTicket: h.get('gh_bind_ticket') ?? undefined, ssoBindTicket: h.get('sso_bind_ticket') ?? undefined,
      regPending: h.get('reg_pending') ?? undefined, suggest: h.get('suggest') ?? undefined }
    if (h.has('token') || h.has('gh_error') || h.has('gh_ticket') || h.has('gh_bound') || h.has('sso_bound') || h.has('tg') || h.has('gh_bind_ticket') || h.has('sso_bind_ticket') || h.has('reg_pending')) {
      history.replaceState(null, '', location.pathname + location.search)
    }
  }
  return oauthResult
}

// download fetches an authenticated file and hands it to the browser.
export async function download(path: string, name: string) {
  const fetchIt = () => fetch(API + path, { headers: { Authorization: 'Bearer ' + (getToken() ?? '') } })
  let resp = await fetchIt()
  if (resp.status === 403) {
    const data = await resp.clone().json().catch(() => ({}))
    if (data.sudoRequired && onSudo && await onSudo()) resp = await fetchIt()
  }
  if (!resp.ok) throw new ApiError(resp.status, (await resp.json().catch(() => ({}))).error || resp.statusText)
  const url = URL.createObjectURL(await resp.blob())
  const a = document.createElement('a')
  a.href = url; a.download = name; a.click()
  setTimeout(() => URL.revokeObjectURL(url), 10000)
}

// upload posts a file as multipart form field "file".
export async function upload<T = any>(path: string, file: File, fields: Record<string, string> = {}): Promise<T> {
  const send = async () => {
    const fd = new FormData()
    fd.append('file', file)
    for (const [k, v] of Object.entries(fields)) fd.append(k, v)
    const resp = await fetch(API + path, { method: 'POST', headers: { Authorization: 'Bearer ' + (getToken() ?? '') }, body: fd })
    const data = await resp.json().catch(() => ({}))
    if (!resp.ok) throw new ApiError(resp.status, data.error || resp.statusText, data)
    return data as T
  }
  track(1)
  try {
    try { return await send() } catch (e) {
      if (needsSudo(e) && onSudo && await onSudo()) return await send()
      throw e
    }
  } finally { track(-1) }
}
