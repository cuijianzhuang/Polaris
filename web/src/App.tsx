import StaffWorkspace, { StaffAccount } from './pages/StaffWorkspace'
import { Component, Suspense, createContext, lazy, useCallback, useContext, useEffect, useLayoutEffect, useState, type ComponentType, type ReactNode } from 'react'
import { createBrowserRouter, RouterProvider, Link, NavLink, Navigate, Route, Routes, useLocation } from 'react-router-dom'
import { BASE, get, getToken, onInflight, post, setToken, setUnauthorizedHandler, takeOAuthResult, wsURL } from './api'
import { Icon } from './components/Icons'
import { GlassButton, GlassLayerMount, glassHostProps } from './components/glass'
import CommandPalette, { type PaletteItem } from './components/CommandPalette'
import { recordRates } from './components/NodeCard'
import { receivedNetHealth } from './netHealth'
import { setPremiumThemes, useTheme } from './theme'
import { usePlugins } from './plugins'
import { useBrand } from './brand'
import { useFeature } from './components/License'
import { ensurePageDict, loadRestInBackground, onDictReady, t } from './i18n'
import LangToggle from './components/LangToggle'
import AppearanceSwitch from './components/AppearanceSwitch'
import PanelSwitcher from './components/PanelSwitcher'
import SidebarAccount from './components/SidebarAccount'
import { ConfirmProvider, LoadFailures, SkeletonRows, ToastProvider } from './components/ui'
import { useMobileKeyboard } from './components/useMobileKeyboard'
import { useMenuDismiss } from './components/useMenuDismiss'
import SudoPrompt from './components/SudoPrompt'
import { SettingsDraftProvider, useSettingsLeave } from './components/SettingsDrafts'
import type { Node } from './types'
import Login from './pages/Login'
// Pages load on demand. After a panel upgrade the old chunk names are gone:
// a failed load reloads the page once to pick up the new build.
function page<T extends { default: ComponentType }>(id: string, load: () => Promise<T>) {
  // The page chunk and its small translation dictionary are independent
  // requests. Start both immediately instead of serialising first paint.
  return lazy(() => Promise.all([ensurePageDict(id), load()]).then(([, m]) => {
    try { sessionStorage.removeItem('polaris-chunk-reload') } catch { /* storage may be blocked */ }
    return m
  }, (err) => {
    let reloaded = false
    try { reloaded = sessionStorage.getItem('polaris-chunk-reload') === '1'; sessionStorage.setItem('polaris-chunk-reload', '1') } catch { /* ignore */ }
    if (!reloaded) location.reload()
    throw err
  }))
}

const PluginPage = page('PluginPage', () => import('./pages/PluginPage'))
const Dashboard = page('Dashboard', () => import('./pages/Dashboard'))
const Stats = page('Stats', () => import('./pages/Stats'))
const Nodes = page('Nodes', () => import('./pages/Nodes'))
const NodeMap = page('NodeMap', () => import('./pages/NodeMap'))
const Probe = page('Probe', () => import('./pages/Probe'))
const Cores = page('Cores', () => import('./pages/Cores'))
const Forwards = page('Forwards', () => import('./pages/Forwards'))
const Inbounds = page('Inbounds', () => import('./pages/Inbounds'))
const Chains = page('Chains', () => import('./pages/Chains'))
const Panels = page('Panels', () => import('./pages/Panels'))
const HA = page('HA', () => import('./pages/HA'))
const Templates = page('Templates', () => import('./pages/Templates'))
const Users = page('Users', () => import('./pages/Users'))
const Shop = page('Shop', () => import('./pages/Shop'))
const Tickets = page('Tickets', () => import('./pages/Tickets'))
const Plans = page('Plans', () => import('./pages/Plans'))
const SubTemplates = page('SubTemplates', () => import('./pages/SubTemplates'))
const Certificates = page('Certificates', () => import('./pages/Certificates'))
const Websites = page('Websites', () => import('./pages/Websites'))
const Settings = page('Settings', () => import('./pages/Settings'))
const Audit = page('Audit', () => import('./pages/Audit'))
const Convert = page('Convert', () => import('./pages/Convert'))
const Domains = page('Domains', () => import('./pages/Domains'))
const Telegram = page('Telegram', () => import('./pages/Telegram'))
const Costs = page('Costs', () => import('./pages/Costs'))
const LicensePage = page('LicensePage', () => import('./pages/LicensePage'))
const OpenVPN = page('OpenVPN', () => import('./pages/OpenVPN'))
const WireGuard = page('WireGuard', () => import('./pages/WireGuard'))
const RemoteDesktop = page('RemoteDesktop', () => import('./pages/RemoteDesktop'))
const Extensions = page('Extensions', () => import('./pages/Extensions'))

// Scope of the session: Telegram node operators see only their own nodes.
// role rides along so pages can tell a member (registered user managing
// their own nodes, batch 2 write UI) from an operator (view/operate only).
const ScopeCtx = createContext<{ scoped: boolean; role: string }>({ scoped: false, role: '' })
export function useScope() { return useContext(ScopeCtx) }

// Live node list shared by pages, fed by the WebSocket.
const NodesCtx = createContext<{ nodes: Node[]; refresh: () => void }>({ nodes: [], refresh: () => {} })
export function useNodes() { return useContext(NodesCtx) }

// sameNodes reports whether two node lists would render identically. It
// compares the serialised payload rather than field by field: the broadcast is
// small, and JSON.stringify preserves key order for objects built the same way.
function sameNodes(a: Node[], b: Node[]): boolean {
  if (a === b) return true
  if (a.length !== b.length) return false
  try { return JSON.stringify(a) === JSON.stringify(b) } catch { return false }
}

function NodesProvider({ children }: { children: ReactNode }) {
  const [nodes, setNodes] = useState<Node[]>([])
  // The panel broadcasts the whole node list every couple of seconds. Replacing
  // the array on an identical payload re-renders every page that reads nodes
  // and re-runs the rate recorder, so keep the previous array when the new one
  // is materially the same.
  const receive = useCallback((items: Node[]) => setNodes((prev) => {
    const next = items.map((n) => ({ ...n, netHealth: receivedNetHealth(n.netHealth) }))
    return sameNodes(prev, next) ? prev : next
  }), [])
  const refresh = useCallback(() => { get<Node[]>('/nodes').then(receive).catch(() => {}) }, [receive])
  useEffect(() => {
    refresh()
    let ws: WebSocket | null = null
    let stop = false
    let retry: ReturnType<typeof setTimeout>
    // Reconnect with a growing, jittered delay (2s → 60s) so a panel restart
    // does not get every open tab back in the same second.
    let delay = 2000
    const connect = () => {
      if (!getToken()) return // signed out: nothing to reconnect to
      let opened = false
      ws = new WebSocket(wsURL())
      ws.onopen = () => {
        opened = true
        if (delay > 2000) refresh() // catch up on what changed while disconnected
        delay = 2000
      }
      ws.onmessage = (e) => {
        try {
          const m = JSON.parse(e.data)
          if (m.type === 'nodes') receive(m.data)
        } catch { /* ignore */ }
      }
      ws.onclose = () => {
        if (stop) return
        // The handshake does not expose its status. A plain request does: an
        // expired session answers 401 there and signs the user out, which
        // unmounts this provider and stops the loop.
        if (!opened) refresh()
        retry = setTimeout(connect, delay / 2 + Math.random() * delay)
        delay = Math.min(delay * 2, 60000)
      }
    }
    connect()
    return () => { stop = true; clearTimeout(retry); ws?.close() }
  }, [refresh, receive])
  useEffect(() => { recordRates(nodes) }, [nodes])
  return <NodesCtx.Provider value={{ nodes, refresh }}>{children}</NodesCtx.Provider>
}

type NavLeaf = { to: string; label: string; icon: (filled: boolean) => ReactNode; end?: boolean; element?: ComponentType; badge?: string }
type NavItem = NavLeaf & { children?: NavLeaf[]; foot?: boolean }

// Sidebar + routes share this one table: related pages form one collapsible
// group, and every leaf carries the lazy component it renders, so the <Routes>
// below never drifts from the menu. Twelve top-level entries (Apple UI batch):
// 统计 folds into 概览, OpenVPN/WireGuard/远程桌面 share 组网与远控, 多机 and
// 高可用 share one group, and 许可证 sits at the sidebar foot (foot: true).
// Routes are unchanged — only the grouping moved.
const nav: NavItem[] = [
  { to: '/', label: t('概览'), icon: (f) => <Icon.Dashboard filled={f} />, children: [
    { to: '/', label: t('仪表盘'), icon: (f) => <Icon.Dashboard filled={f} />, end: true, element: Dashboard },
    { to: '/stats', label: t('统计'), icon: (f) => <Icon.Stats filled={f} />, element: Stats },
  ] },
  { to: '/nodes', label: t('节点'), icon: (f) => <Icon.Nodes filled={f} />, children: [
    { to: '/nodes', label: t('节点列表'), icon: (f) => <Icon.NodeList filled={f} />, element: Nodes },
    { to: '/map', label: t('节点地图'), icon: (f) => <Icon.NodeMap filled={f} />, element: NodeMap },
    { to: '/probe', label: t('探针'), icon: (f) => <Icon.Probe filled={f} />, element: Probe },
    { to: '/cores', label: t('内核'), icon: (f) => <Icon.Cores filled={f} />, element: Cores },
    { to: '/costs', label: t('服务器成本'), icon: (f) => <Icon.Costs filled={f} />, element: Costs },
  ] },
  { to: '/inbounds', label: t('入站与转发'), icon: (f) => <Icon.Inbound filled={f} />, children: [
    { to: '/inbounds', label: t('入站'), icon: (f) => <Icon.Inbounds filled={f} />, element: Inbounds },
    { to: '/templates', label: t('入站模板'), icon: (f) => <Icon.Templates filled={f} />, element: Templates },
    { to: '/forwards', label: t('端口转发'), icon: (f) => <Icon.Forwards filled={f} />, element: Forwards },
  ] },
  { to: '/openvpn', label: t('组网与远控'), icon: (f) => <Icon.Mesh filled={f} />, children: [
    { to: '/openvpn', label: 'OpenVPN', icon: (f) => <Icon.Openvpn filled={f} />, element: OpenVPN },
    { to: '/wireguard', label: 'WireGuard', icon: (f) => <Icon.Wireguard filled={f} />, element: WireGuard },
    { to: '/remote-desktop', label: t('远程桌面'), icon: (f) => <Icon.Remote filled={f} />, element: RemoteDesktop },
  ] },
  { to: '/chains', label: t('链路与路由'), icon: (f) => <Icon.Route filled={f} />, element: Chains },
  { to: '/panels', label: t('多机与高可用'), icon: (f) => <Icon.Panels filled={f} />, children: [
    { to: '/panels', label: t('多机'), icon: (f) => <Icon.Multi filled={f} />, element: Panels },
    { to: '/ha', label: t('高可用'), icon: (f) => <Icon.Ha filled={f} />, element: HA },
  ] },
  { to: '/users', label: t('用户'), icon: (f) => <Icon.Users filled={f} />, children: [
    { to: '/users', label: t('用户'), icon: (f) => <Icon.Users filled={f} />, element: Users },
    { to: '/plans', label: t('套餐'), icon: (f) => <Icon.Plans filled={f} />, element: Plans },
    { to: '/shop', label: t('售卖'), icon: (f) => <Icon.Shop filled={f} />, element: Shop },
    { to: '/tickets', label: t('工单'), icon: (f) => <Icon.Tickets filled={f} />, element: Tickets },
  ] },
  { to: '/sub-templates', label: t('订阅'), icon: (f) => <Icon.Subscription filled={f} />, children: [
    { to: '/sub-templates', label: t('订阅设置'), icon: (f) => <Icon.SubSettings filled={f} />, element: SubTemplates },
    { to: '/convert', label: t('订阅转换'), icon: (f) => <Icon.Convert filled={f} />, element: Convert },
  ] },
  { to: '/domains', label: t('域名与证书'), icon: (f) => <Icon.Domains filled={f} />, children: [
    { to: '/domains', label: t('域名与 DDNS'), icon: (f) => <Icon.Ddns filled={f} />, element: Domains },
    { to: '/certificates', label: t('证书'), icon: (f) => <Icon.Certificates filled={f} />, element: Certificates },
    { to: '/websites', label: t('网站与 443 入口'), icon: (f) => <Icon.Websites filled={f} />, element: Websites },
  ] },
  { to: '/extensions', label: t('扩展'), icon: (f) => <Icon.Extensions filled={f} />, element: Extensions },
  { to: '/settings', label: t('系统'), icon: (f) => <Icon.System filled={f} />, children: [
    { to: '/settings', label: t('设置'), icon: (f) => <Icon.Settings filled={f} />, element: Settings },
    { to: '/telegram', label: t('Telegram 机器人'), icon: (f) => <Icon.TelegramBot filled={f} />, element: Telegram },
    { to: '/audit', label: t('审计日志'), icon: (f) => <Icon.Audit filled={f} />, element: Audit },
  ] },
  { to: '/license', label: t('许可证'), icon: (f) => <Icon.License filled={f} />, element: LicensePage, foot: true },
]

// Route leaves derived from the nav table (groups expand to their children).
const routeLeaves = nav.flatMap((n) => n.children ?? [n])

// TopProgress is a thin bar shown while API requests are in flight (after a
// short delay, so fast requests do not flicker).
function TopProgress() {
  const [show, setShow] = useState(false)
  useEffect(() => {
    let t: ReturnType<typeof setTimeout> | undefined
    const off = onInflight((n) => {
      clearTimeout(t)
      if (n > 0) t = setTimeout(() => setShow(true), 150)
      else setShow(false)
    })
    return () => { off(); clearTimeout(t) }
  }, [])
  return <div className={'topbar' + (show ? ' on' : '')} aria-hidden="true" />
}

// NavGroup is a collapsible sidebar entry; it opens itself while one of its
// pages is shown. Sub-item icons are always shown; the filled glyph marks
// the selected entry (and its parent group) only.
function NavGroup({ item, folded, onUnfold }: { item: NavItem; folded: boolean; onUnfold: () => void }) {
  const loc = useLocation()
  const here = item.children!.some((c) => loc.pathname === c.to || loc.pathname.startsWith(c.to + '/'))
  const groupID = 'nav-group-' + item.to.replace(/\W/g, '-')
  const [open, setOpen] = useState(here)
  useEffect(() => { if (here) setOpen(true) }, [here])
  return (
    <div className={'navgroup' + (open ? ' open' : '') + (here ? ' current' : '')}>
      <button type="button" className={'nav' + (here && !open ? ' active' : '')} aria-expanded={open} aria-controls={groupID} title={folded ? item.label : undefined} onClick={() => { if (folded) { setOpen(true); onUnfold() } else setOpen(!open) }}>
        {item.icon(here)}<span className="nav-label">{item.label}</span>
        {item.badge && <span className="nav-badge">{item.badge}</span>}
        <span className="chev" aria-hidden="true"><Icon.Chevron /></span>
      </button>
      <div className="navsub" id={groupID}>
        {item.children!.map((c) => (
          <NavLink key={c.to} to={c.to} end={c.end} className="nav" title={folded ? c.label : undefined}>
            {({ isActive }) => <>{c.icon(isActive)}<span className="nav-label">{c.label}</span>{c.badge && <span className="nav-badge">{c.badge}</span>}</>}
          </NavLink>
        ))}
      </div>
    </div>
  )
}

// NavLeafLink is a top-level entry without children (链路与路由, 扩展, 许可证).
function NavLeafLink({ item, folded }: { item: NavItem; folded: boolean }) {
  return (
    <NavLink to={item.to} end={item.end} className="nav" title={folded ? item.label : undefined}>
      {({ isActive }) => <>{item.icon(isActive)}<span className="nav-label">{item.label}</span>{item.badge && <span className="nav-badge">{item.badge}</span>}</>}
    </NavLink>
  )
}

// ThemeToggle cycles light → dark → follow system; it is the compact
// top-bar form of the appearance control — the account menu carries the
// three-state segmented AppearanceSwitch instead. Accents live in 设置.
function ThemeToggle({ themesOK }: { themesOK: boolean }) {
  const [th, setTh] = useTheme()
  if (th.style !== 'default' && themesOK) return null // an exclusive theme has its own palette
  const next = { light: 'dark', dark: 'system', system: 'light' } as const
  const label = { light: t('浅色'), dark: t('深色'), system: t('跟随系统') }[th.mode]
  return (
    <button type="button" className="theme-btn" title={t('主题：{label}（点击切换）', { label })} aria-label={t('主题：{label}', { label })}
      onClick={() => setTh({ ...th, mode: next[th.mode] })}>
      {th.mode === 'light' ? <Icon.Sun /> : th.mode === 'dark' ? <Icon.Moon /> : <Icon.Monitor />}
    </button>
  )
}

// Bottom tab bar on phones: the pages used most, plus 更多 for the full menu.
const tabs = [
  { to: '/', label: t('仪表盘'), icon: <Icon.Dashboard />, end: true },
  { to: '/nodes', label: t('节点'), icon: <Icon.Server /> },
  { to: '/inbounds', label: t('入站'), icon: <Icon.Inbound /> },
  { to: '/users', label: t('用户'), icon: <Icon.Users /> },
]

// PageBoundary keeps a failing page from blanking the whole panel: the menu
// stays and the error is shown (it resets on navigation via main's key).
class PageBoundary extends Component<{ children: ReactNode }, { error: Error | null }> {
  state = { error: null as Error | null }
  static getDerivedStateFromError(error: Error) { return { error } }
  componentDidCatch(error: Error) { console.error(error) }
  render() {
    if (!this.state.error) return this.props.children
    return (
      <div className="card" style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
        <h2>{t('页面出错了')}</h2>
        <div className="note bad mono small" style={{ overflowWrap: 'anywhere' }}>{this.state.error.message}</div>
        <div><GlassButton size="md" onClick={() => location.reload()}>{t('重新加载')}</GlassButton></div>
      </div>
    )
  }
}

// AppShellSkeleton is the first paint while the session role loads: it
// mirrors the real console shell (sidebar, top bar, content) with shimmer
// placeholders, so the page looks like it is materialising instead of a
// bare "加载中…" card on an empty page. The brand logo pulses and a
// spinner + "加载中…" line say it is loading, not stuck.
function AppShellSkeleton() {
  const { title } = useBrand()
  return (
    <div className="app" aria-busy="true" aria-label={t('加载中')}>
      <header className="mtop" aria-hidden="true">
        <span className="mtop-btn"><span className="skeleton" style={{ width: 20, height: 20, borderRadius: 6 }} /></span>
        <div className="mtop-title"><span className="sk-brand-logo"><Icon.Brand size={26} /></span><span>{title}</span></div>
        <span className="mtop-btn"><span className="skeleton" style={{ width: 20, height: 20, borderRadius: 6 }} /></span>
      </header>
      <nav className="side" aria-hidden="true">
        <div className="brand">
          <span className="sk-brand-logo"><Icon.Brand size={30} /></span>
          <span className="brand-name">{title}</span>
        </div>
        <div className="side-menu">
          {[72, 58, 66, 52, 70, 60, 64, 56].map((w, i) => (
            <div key={i} className="sk-nav-item">
              <span className="skeleton sk-nav-ico" />
              <span className="skeleton" style={{ width: `${w}%`, height: 13 }} />
            </div>
          ))}
        </div>
        <div className="side-foot">
          <div className="sk-nav-item">
            <span className="skeleton" style={{ width: 32, height: 32, borderRadius: '50%' }} />
            <span style={{ flex: 1, display: 'flex', flexDirection: 'column', gap: 6 }}>
              <span className="skeleton" style={{ width: '70%', height: 12 }} />
              <span className="skeleton" style={{ width: '45%', height: 10 }} />
            </span>
          </div>
        </div>
      </nav>
      <main className="main">
        <header className="workspace-bar" aria-hidden="true">
          <span className="skeleton" style={{ width: 180, height: 14 }} />
          <span className="skeleton" style={{ width: 250, height: 32, borderRadius: 6 }} />
        </header>
        <div className="page-content">
          <div className="top">
            <span className="skeleton" style={{ width: 200, height: 25 }} />
            <span className="skeleton" style={{ width: 120, height: 36, borderRadius: 8 }} />
          </div>
          <div className="sk-loading"><span className="spin" aria-hidden="true" />{t('加载中…')}</div>
          <SkeletonRows rows={6} cols={4} />
        </div>
      </main>
    </div>
  )
}

// PageSkeleton is the Suspense fallback for lazily loaded pages: a title
// bar and shimmer table rows inside the already-rendered shell, instead
// of a bare "加载中…" line.
function PageSkeleton() {
  return (
    <div aria-busy="true" aria-label={t('加载中')}>
      <div className="top" style={{ marginBottom: 24 }}>
        <span className="skeleton" style={{ width: 180, height: 25 }} />
        <span className="skeleton" style={{ width: 110, height: 36, borderRadius: 8 }} />
      </div>
      <div className="sk-loading"><span className="spin" aria-hidden="true" />{t('加载中…')}</div>
      <SkeletonRows rows={6} cols={4} />
    </div>
  )
}

function Layout({ user, avatarURL, onLogout, children }: { user: string; avatarURL?: string; onLogout: () => Promise<void>; children: ReactNode }) {
  useMobileKeyboard()
  useMenuDismiss()
  const leave = useSettingsLeave()
  const { title } = useBrand()
  const [menu, setMenu] = useState(false) // the sidebar, as a drawer on phones
  // On wide screens the sidebar folds to an icon rail; remembered per browser.
  const [folded, setFolded] = useState(() => { try { return localStorage.getItem('polaris.sidebar') === 'folded' } catch { return false } })
  const fold = (v: boolean) => { setFolded(v); try { localStorage.setItem('polaris.sidebar', v ? 'folded' : 'open') } catch { /* private mode */ } }
  useEffect(() => { document.title = title }, [title])
  const themesOK = useFeature('themes')
  useEffect(() => { setPremiumThemes(themesOK) }, [themesOK])
  const loc = useLocation()
  useEffect(() => { setMenu(false) }, [loc.pathname])
  useEffect(() => {
    if (!menu) return
    const esc = (e: KeyboardEvent) => { if (e.key === 'Escape') setMenu(false) }
    document.addEventListener('keydown', esc)
    document.body.classList.add('noscroll')
    return () => { document.removeEventListener('keydown', esc); document.body.classList.remove('noscroll') }
  }, [menu])
  const { scoped } = useScope()
  const accountName = user.replace(/^tg:/, '')
  const accountRole = scoped ? t('节点管理员') : user.startsWith('tg:') ? t('Telegram 登录') : t('管理员')
  const { nodes } = useNodes()
  const [palette, setPalette] = useState(false)
  useEffect(() => {
    const k = (e: KeyboardEvent) => { if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') { e.preventDefault(); setPalette((x) => !x) } }
    document.addEventListener('keydown', k)
    return () => document.removeEventListener('keydown', k)
  }, [])
  useLayoutEffect(() => { setPalette(false) }, [loc.pathname, loc.search])
  // Installed plugins add their admin pages under 扩展.
  const plugins = usePlugins(!scoped)
  const items = nav.map((n) => {
    const pg = (plugins?.plugins ?? []).filter((p) => p.enabled).flatMap((p) => (p.manifest.pages ?? []).map((x) => ({ to: `/plugins/${p.id}/${x.id}`, label: x.title, icon: (f: boolean) => <Icon.Plugin filled={f} /> })))
    const ext = n.to === '/extensions' && pg.length > 0 ? { ...n, children: [{ to: '/extensions', label: t('扩展管理'), icon: (f: boolean) => <Icon.ExtManage filled={f} /> }, ...pg] } : n
    return n.to === '/nodes' && nodes.length > 0 ? { ...ext, badge: `${nodes.filter((x) => x.connected).length}/${nodes.length}` } : ext
  })
  const pages: PaletteItem[] = scoped
    ? [{ id: 'p/nodes', label: t('我的节点'), icon: <Icon.Server />, to: '/nodes', group: t('页面') }]
    : items.flatMap((n) => n.children ?? [n]).map((n) => ({ id: 'p' + n.to, label: n.label, icon: n.icon(false), to: n.to, group: t('页面') }))
  const isMac = /Mac|iPhone|iPad/.test(navigator.platform)
  const inTabs = tabs.some((tb) => (tb.end ? loc.pathname === tb.to : loc.pathname.startsWith(tb.to)))
  const currentPage = pages.find((p) => p.to === '/' ? loc.pathname === '/' : loc.pathname === p.to || loc.pathname.startsWith(p.to + '/'))
  const currentSection = items.find((item) => item.children?.some((child) => loc.pathname === child.to || loc.pathname.startsWith(child.to + '/')))
  return (
    <div className={'app' + (folded ? ' folded' : '')}>
      <TopProgress />
      <header className="mtop">
        <GlassButton size="md" className="w-10 !px-0" aria-label={t('打开菜单')} aria-expanded={menu} onClick={() => setMenu(true)} icon={<Icon.Menu />} />
        <div className="mtop-title"><Icon.Brand size={26} /><span>{title}</span></div>
        <GlassButton size="md" className="w-10 !px-0" aria-label={t('搜索')} onClick={() => setPalette(true)} icon={<Icon.Search />} />
        <ThemeToggle themesOK={themesOK} />
      </header>
      <div className={'side-mask' + (menu ? ' on' : '')} onClick={() => setMenu(false)} aria-hidden="true" />
      <nav id="console-sidebar" className={'side' + (menu ? ' open' : '')} aria-label={t('主导航')}>
        {/* No glass layer on the sidebar: it is a full-height layout
            surface, and the engine's backdrop snapshot mis-registers on
            it (diagonal smears on real GPUs). Glass stays on controls. */}
        <div className="brand"><Icon.Brand size={30} /><span className="brand-name">{title}</span><button type="button" className="side-close" aria-label={t('关闭菜单')} onClick={() => setMenu(false)}><Icon.Close /></button></div>
        <div className="side-menu">
          {scoped ? (
            <>
              <NavLink to="/nodes" className="nav" title={folded ? t('我的节点') : undefined}><Icon.Server />{t('我的节点')}</NavLink>
              <div className="navsec">{t('仅可操作分配给你的节点')}</div>
              {!user.startsWith('tg:') && <NavLink to="/account" className="nav"><Icon.Lock />{t('我的账号')}</NavLink>}
            </>
          ) : (
            <>
              {items.filter((n) => !n.foot).map((n) => n.children ? <NavGroup key={n.label} item={n} folded={folded} onUnfold={() => fold(false)} /> : <NavLeafLink key={n.to} item={n} folded={folded} />)}
            </>
          )}
        </div>
        {!scoped && items.filter((n) => n.foot).map((n) => <div key={n.to} className="side-license"><NavLeafLink item={n} folded={folded} /></div>)}
        <PanelSwitcher inSidebar />
        <SidebarAccount name={accountName} role={accountRole} avatarURL={avatarURL} folded={folded}
          securityURL={scoped ? user.startsWith('tg:') ? undefined : '/account' : '/settings#security'}
          preferences={<><LangToggle /><AppearanceSwitch themesOK={themesOK} /></>}
          onLogout={async () => { if (await leave()) await onLogout() }} />
      </nav>
      <main className="main">
        <header className="workspace-bar">
          <GlassButton size="sm" className="w-9 !px-0" aria-label={folded ? t('展开侧栏') : t('收起侧栏')} aria-pressed={folded} aria-controls="console-sidebar" title={folded ? t('展开侧栏') : t('收起侧栏')} onClick={() => fold(!folded)} icon={<Icon.Fold />} />
          <nav className="workspace-breadcrumb" aria-label={t('当前位置')}>
            <Link to="/"><span>{t('控制台')}</span></Link><span aria-hidden="true">/</span>
            {currentSection && currentSection.label !== currentPage?.label && <><span className="workspace-section">{currentSection.label}</span><span aria-hidden="true">/</span></>}
            <b aria-current="page">{currentPage?.label ?? title}</b>
          </nav>
          <GlassButton size="md" className="workspace-search !justify-start" aria-label={t('搜索')} onClick={() => setPalette(true)} icon={<Icon.Search />} iconPosition="start"><span>{scoped ? t('搜索页面、节点…') : t('搜索页面、节点、用户…')}</span><kbd>{isMac ? '⌘' : 'Ctrl'} K</kbd></GlassButton>
        </header>
        <div className="page-content" key={loc.pathname}><LoadFailures /><PageBoundary>{children}</PageBoundary></div>
      </main>
      <CommandPalette open={palette} onClose={() => setPalette(false)} pages={pages} nodes={nodes} searchUsers={!scoped} />
      {!scoped && <nav {...glassHostProps()} className="mtabs" aria-label={t('快捷导航')}>
        <GlassLayerMount />
        {tabs.map((tb) => <NavLink key={tb.to} to={tb.to} end={tb.end} className="mtab">{tb.icon}<span>{tb.label}</span></NavLink>)}
        <button type="button" className={'mtab' + (!inTabs || menu ? ' active' : '')} onClick={() => setMenu(true)}><Icon.More /><span>{t('更多')}</span></button>
      </nav>}
    </div>
  )
}

function Session() {
  // The English dictionary loads in two phases: the shell dictionaries
  // before first paint, the rest in the background (see i18n.ts). When
  // the rest arrives, re-render once so any label that briefly fell back
  // to Chinese shows its English translation.
  const [, setDictTick] = useState(0)
  useEffect(() => {
    loadRestInBackground()
    return onDictReady(() => setDictTick((x) => x + 1))
  }, [])
  const [user, setUser] = useState<string | null>(() => {
    const r = takeOAuthResult() // GitHub sign-in lands here with a session token
    if (r.token) { setToken(r.token); return r.user ?? '…' }
    if (r.tg) return null // Telegram sign-in link: exchanged below
    return getToken() ? '…' : null
  })
  const [scoped, setScoped] = useState(false)
  const [role, setRole] = useState<string | null>(null)
  const [avatar, setAvatar] = useState({ username: '', url: '' })
  const avatarURL = avatar.username === user ? avatar.url : ''
  const [accessError, setAccessError] = useState('')
  const [tgBusy, setTgBusy] = useState(() => !!takeOAuthResult().tg)
  useEffect(() => {
    setUnauthorizedHandler(() => { setToken(null); setUser(null); setScoped(false); setRole(null); setAvatar({ username: '', url: '' }) })
    const r = takeOAuthResult()
    if (r.tg) {
      setToken(null)
      post<{ token: string; username: string }>('/auth/tg', { code: r.tg })
        .then((x) => { setToken(x.token); setUser(x.username) })
        .catch((e) => { r.error = e instanceof Error ? e.message : String(e) })
        .finally(() => setTgBusy(false))
    }
  }, [])
  useEffect(() => {
    if (!user || !getToken()) return
    get<{ username: string; role?: string; scoped?: boolean; nodeIds?: string[]; avatarURL?: string }>('/auth/me').then((m) => { setUser(m.username); setAvatar({ username: m.username, url: m.avatarURL || '' }); setRole(m.role || 'owner'); setScoped(m.role === 'operator' || m.role === 'member' || !!m.scoped || !!m.nodeIds); setAccessError('') }).catch((e) => setAccessError(String(e)))
  }, [user === null])
  useEffect(() => {
    const refreshAvatar = () => { get<{ username: string; avatarURL?: string }>('/auth/me').then((m) => setAvatar({ username: m.username, url: m.avatarURL || '' })).catch(() => {}) }
    window.addEventListener('polaris-avatar-updated', refreshAvatar)
    return () => window.removeEventListener('polaris-avatar-updated', refreshAvatar)
  }, [])
  const logout = () => post('/auth/logout').catch(() => {}).finally(() => { setToken(null); setUser(null); setScoped(false); setRole(null); setAvatar({ username: '', url: '' }) })
  if (tgBusy) return <div className="login"><div className="card" style={{ alignItems: 'center' }}>{t('正在通过 Telegram 登录…')}</div></div>
  return (
    <ToastProvider>
      <ConfirmProvider>
        <SudoPrompt />
        <SettingsDraftProvider>
          {!user ? (
            <Login onLogin={(u) => { setRole(null); setAccessError(''); setUser(u) }} />
          ) : role === null ? (
            accessError ? (
              <div className="card" style={{ margin: 20 }}><p role="alert">{t('无法读取账号权限')}</p><GlassButton size="md" onClick={() => location.reload()}>{t('重新加载')}</GlassButton></div>
            ) : <AppShellSkeleton />
          ) : !['owner', 'operator', 'viewer', 'support', 'finance', 'member'].includes(role) ? (
            <div className="card" style={{ margin: 20 }}><p role="alert">{t('无法读取账号权限')}</p><GlassButton size="md" onClick={logout}>{t('退出登录')}</GlassButton></div>
          ) : ['viewer', 'support', 'finance'].includes(role) ? (
            <StaffWorkspace role={role} username={user} avatarURL={avatarURL} onLogout={logout} />
          ) : (
            <ScopeCtx.Provider value={{ scoped, role }}>
              <NodesProvider>
                <Layout user={user} avatarURL={avatarURL} onLogout={logout}>
                  <Suspense fallback={<PageSkeleton />}>
                  {scoped ? (
                    <Routes>
                      <Route path="/nodes" element={<Nodes />} />
                      <Route path="/account" element={<StaffAccount />} />
                      <Route path="*" element={<Navigate to="/nodes" replace />} />
                    </Routes>
                  ) : (
                    <Routes>
                      {routeLeaves.map((r) => {
                        const El = r.element
                        return <Route key={r.to} path={r.to} element={El ? <El /> : undefined} />
                      })}
                      <Route path="/plugins/:id/:page" element={<PluginPage />} />
                      <Route path="*" element={<Navigate to="/" replace />} />
                    </Routes>
                  )}
                  </Suspense>
                </Layout>
              </NodesProvider>
            </ScopeCtx.Provider>
          )}
        </SettingsDraftProvider>
      </ConfirmProvider>
    </ToastProvider>
  )
}

// A data router lets unsaved settings block links, command navigation and Back.
// Consume OAuth fragments before the router takes its initial location snapshot.
takeOAuthResult()
const router = createBrowserRouter([{ path: '*', element: <Session /> }], { basename: BASE.replace(/\/$/, '') || '/' })
export default function App() { return <RouterProvider router={router} /> }
