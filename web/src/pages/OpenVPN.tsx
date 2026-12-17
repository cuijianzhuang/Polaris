import { useEffect, useMemo, useState } from 'react'
import { Link } from 'react-router-dom'
import { del, download, get, post, put } from '../api'
import { useNodes } from '../App'
import { GlassButton } from '../components/glass'
import { PageSizeSelect, usePageSize } from '../components/PageSize'
import { StackedBars } from '../components/Charts'
import { VPNCASettings } from '../components/VPNCASettings'
import { copyText, Empty, Modal, PageHeader, Switch, Toolbar, useAction, useConfirm, useLoad, usePoll, useToast } from '../components/ui'
import { ago, bps, bytes, date, datetime, daysLeft, uptime } from '../format'
import { t } from '../i18n'
import type { Inbound } from '../types'

// The OpenVPN module page: CA state (the shared VPNCASettings block,
// also used by the settings tab), every openvpn inbound across nodes,
// and the panel-wide client certificate roster. Per-user issue lives
// in the user drawer; the roster covers reissue / revoke.


type RosterRow = {
  id: string
  userId: string; username: string; email: string; vpnUsername: string
  serial: string; status: 'active' | 'revoked' | 'expired'
  notBefore: string; notAfter: string; issuedAt: string; expiresAt: string
  revokedAt?: string | null; deviceId?: string; deviceName?: string
  inboundCount: number
}

const statusLabel: Record<RosterRow['status'], string> = {
  active: t('有效'),
  revoked: t('已吊销'),
  expired: t('已过期'),
}

// Table-shaped loading placeholder: the section keeps its real
// table header and the body rows become shimmer bars (the site's
// .skeleton language, cf. SkeletonRows in components/ui), so a
// section's shape does not change when its data lands.
function SkelRows({ rows, cols }: { rows: number; cols: number }) {
  return Array.from({ length: rows }, (_, i) => (
    <tr key={i} aria-hidden="true">
      {Array.from({ length: cols }, (_, j) => (
        <td key={j}><span className="skeleton" style={{ width: j === 0 ? '72%' : '52%', opacity: 1 - i * 0.12 }} /></td>
      ))}
    </tr>
  ))
}

type BatchResult = {
  userId: string; username?: string; ok: boolean; serial?: string; error?: string
}

type SessionRow = {
  userId: string; username: string; email: string; vpnUsername: string
  inboundId: string; inboundTag: string; nodeId: string; nodeName: string
  virtualIp: string; lastSeen: string
  // Rich fields from the daemon's management status (newer agents);
  // absent on rows derived from an old agent's IP-only report.
  cn?: string; realAddr?: string; bytesIn?: number; bytesOut?: number; upBps?: number; downBps?: number
  connectedSince?: string; durationSec?: number
  // Device attribution (batch 3): both keys are present only when
  // the panel could attribute the session to a device — deviceId ""
  // is the default device, so presence, not value, is the signal;
  // unattributed rows render "—".
  deviceId?: string; deviceName?: string
}

// Session device label, same wording as the roster column: a
// device with a name shows it (the default device can be renamed
// too), an unnamed default device reads 默认设备, an unnamed named
// device reads 未命名设备, both named devices carrying the
// ~DeviceID suffix, and an unattributed row shows "—".
function sessionDeviceLabel(r: SessionRow): string {
  if (r.deviceId === undefined) return '—'
  if (!r.deviceId) return r.deviceName || t('默认设备')
  return `${r.deviceName || t('未命名设备')} · ~${r.deviceId}`
}

type EventRow = {
  id: string; at: string; kind: 'connect' | 'disconnect' | 'auth_failed' | 'locked'
  userId: string; username: string; cn: string
  inboundId: string; inboundTag: string; nodeId: string; nodeName: string
  remoteIp: string; virtualIp: string; bytesIn: number; bytesOut: number
  lockedUntil?: string
}

const eventKindLabel: Record<EventRow['kind'], string> = {
  connect: t('连接'),
  disconnect: t('断开'),
  auth_failed: t('认证失败'),
  locked: t('已锁定'),
}

type TrafficResp = {
  days: number; from: string; to: string
  daily: { day: string; up: number; down: number }[]
  inbounds: { inboundId: string; tag: string; nodeId: string; nodeName: string; up: number; down: number }[]
  topUsers: { userId: string; username: string; up: number; down: number }[]
  users: { userId: string; username: string }[]
}

export default function OpenVPN() {
  const { nodes } = useNodes()
  const inbounds = useLoad((signal) => get<Inbound[]>('/inbounds?core=openvpn', signal))
  const sessions = useLoad((signal) => get<SessionRow[]>('/openvpn/sessions', signal))
  // Summary strip: one aggregate endpoint whose counts are defined
  // to match the sections below (sessions counted from the same
  // rows, expiring with the roster's 30-day predicate).
  const summary = useLoad((signal) => get<{ nodes: number; sessions: number; certs: number; expiring: number }>('/openvpn/summary', signal))
  usePoll(summary.reload, 15000)
  // Live blocks poll on the site's usual live cadence (15s, cf.
  // TagTraffic / UserNotices): usePoll pauses while the tab is
  // hidden and refreshes on return; a failed poll keeps the data
  // already on screen (useLoad only swaps data on success).
  usePoll(sessions.reload, 15000)
  usePoll(inbounds.reload, 15000)
  const { busy, run } = useAction()
  const confirm = useConfirm()
  const toast = useToast()
  const [q, setQ] = useState('')
  // Traffic section: per-inbound dimension, 30 days by default.
  const [tDays, setTDays] = useState(30)
  const [tUser, setTUser] = useState('')
  const [tInbound, setTInbound] = useState('')
  const traffic = useLoad((signal) => get<TrafficResp>(
    `/openvpn/traffic?days=${tDays}${tUser ? `&user=${encodeURIComponent(tUser)}` : ''}${tInbound ? `&inbound=${encodeURIComponent(tInbound)}` : ''}`, signal),
    [tDays, tUser, tInbound])
  const tPts = useMemo(() => (traffic.data?.daily ?? []).map((p) => {
    const [, m, dd] = p.day.split('-')
    return { label: `${+m}/${+dd}`, tip: p.day, up: p.up, down: p.down }
  }), [traffic.data])
  const tTotal = (traffic.data?.daily ?? []).reduce((a, p) => a + p.up + p.down, 0)
  // Remount the CA block after roster mutations so its active /
  // revoked counters refresh with the roster.
  const [caEpoch, setCaEpoch] = useState(0)
  // Roster view state: search + status filter + sort + page, all
  // server-side (the /users q / limit / offset pattern) — the roster
  // grows with every issued certificate, so the page never holds it
  // whole. The multi-select behind the batch actions is keyed by
  // user id and survives page turns; only active default-device
  // rows offer it, matching the per-row actions.
  const [statusFilter, setStatusFilter] = useState<'all' | 'active' | 'revoked' | 'expiring'>('all')
  const [sortBy, setSortBy] = useState<'issued' | 'expiry'>('issued')
  const [rpage, setRpage] = useState(0)
  const [pageSize, setPageSize] = usePageSize()
  useEffect(() => setRpage(0), [q, statusFilter, sortBy, pageSize])
  const roster = useLoad((signal) => get<{ items: RosterRow[]; total: number; expiring: RosterRow[] }>(
    `/openvpn/certs?limit=${pageSize}&offset=${rpage * pageSize}&sort=${sortBy}${statusFilter !== 'all' ? `&status=${statusFilter}` : ''}&q=${encodeURIComponent(q)}`, signal),
    [q, statusFilter, sortBy, rpage, pageSize])
  const rows = roster.data?.items ?? []
  const rosterTotal = roster.data?.total ?? 0
  useEffect(() => { const maxPage = Math.max(0, Math.ceil(rosterTotal / pageSize) - 1); if (rpage > maxPage) setRpage(maxPage) }, [rosterTotal, rpage, pageSize])
  const [sel, setSel] = useState<Set<string>>(new Set())
  const [batchResults, setBatchResults] = useState<BatchResult[] | null>(null)
  // Events tab: connection / disconnect / auth-failure history,
  // server-side filtered + paged like the roster (same shared page
  // size). The CSV export reuses the exact same filter string.
  const [tab, setTab] = useState<'main' | 'events'>('main')
  const [evQ, setEvQ] = useState('')
  const [evKind, setEvKind] = useState<'' | EventRow['kind']>('')
  const [evInbound, setEvInbound] = useState('')
  const [evFrom, setEvFrom] = useState('')
  const [evTo, setEvTo] = useState('')
  const [evPage, setEvPage] = useState(0)
  useEffect(() => setEvPage(0), [evQ, evKind, evInbound, evFrom, evTo, pageSize])
  const evQuery = useMemo(() => {
    const p = new URLSearchParams()
    if (evQ) p.set('q', evQ)
    if (evKind) p.set('kind', evKind)
    if (evInbound) p.set('inbound', evInbound)
    if (evFrom) p.set('from', new Date(evFrom).toISOString())
    if (evTo) p.set('to', new Date(evTo).toISOString())
    return p.toString()
  }, [evQ, evKind, evInbound, evFrom, evTo])
  const events = useLoad((signal) => get<{ items: EventRow[]; total: number }>(
    `/openvpn/events?limit=${pageSize}&offset=${evPage * pageSize}${evQuery ? `&${evQuery}` : ''}`, signal),
    [evQuery, evPage, pageSize])
  const evRows = events.data?.items ?? []
  const evTotal = events.data?.total ?? 0
  // Admin-issued one-time download link: the roster row picks the
  // user + certificate, the modal picks the inbound, and the minted
  // URL is held only in this state — the server stores just its
  // hash, so closing the modal loses it for good.
  const [linkRow, setLinkRow] = useState<RosterRow | null>(null)
  const [linkInbound, setLinkInbound] = useState('')
  const [linkResult, setLinkResult] = useState<{ url: string; expiresAt: string } | null>(null)

  const openLinkModal = (r: RosterRow) => {
    setLinkRow(r)
    setLinkInbound(inbounds.data?.[0]?.id ?? '')
    setLinkResult(null)
  }

  const mintLink = async () => {
    if (!linkRow || !linkInbound) return
    const res = await run(() => post<{ url: string; expiresAt: string }>('/openvpn/certs/token-link', { userId: linkRow.userId, inboundId: linkInbound, certId: linkRow.id }))
    if (res) setLinkResult(res)
  }
  // Admin direct download: same modal shape as the one-time link
  // (pick the inbound for this certificate), but the admin receives
  // the profile file itself. The file name follows the server's
  // download naming rule (sanitised inbound tag + .ovpn).
  const [dlRow, setDlRow] = useState<RosterRow | null>(null)
  const [dlInbound, setDlInbound] = useState('')
  const openDlModal = (r: RosterRow) => {
    setDlRow(r)
    setDlInbound(inbounds.data?.[0]?.id ?? '')
  }
  const doDownload = async () => {
    if (!dlRow || !dlInbound) return
    const tag = inbounds.data?.find((i) => i.id === dlInbound)?.tag ?? 'openvpn'
    const name = tag.replace(/[^a-zA-Z0-9-_]/g, '-') + '.ovpn'
    const ok = await run(async () => {
      await download(`/openvpn/certs/download?userId=${encodeURIComponent(dlRow.userId)}&inboundId=${encodeURIComponent(dlInbound)}&certId=${encodeURIComponent(dlRow.id)}`, name)
      return true
    }, t('已下载'))
    if (ok) setDlRow(null)
  }
  // Per-inbound enabled overrides so a toggle refreshes just that
  // row instead of reloading the whole table.
  const [enabledOverride, setEnabledOverride] = useState<Record<string, boolean>>({})
  const [logView, setLogView] = useState<{ title: string; text: string } | null>(null)

  const nodeHost = (id: string) => {
    const n = nodes.find((x) => x.id === id)
    return n?.domain || n?.publicIpv4 || n?.address || ''
  }
  // Batch actions go through the per-user batch endpoint, which
  // acts on the user's DEFAULT device — so only default-device rows
  // are selectable; named devices are acted on per row via certId.
  const selectable = rows.filter((r) => r.status === 'active' && !r.deviceId)

  const afterMutation = () => { roster.reload(); setSel(new Set()); setCaEpoch((e) => e + 1) }

  const toggleSel = (userId: string, on: boolean) =>
    setSel((s) => { const n = new Set(s); if (on) n.add(userId); else n.delete(userId); return n })

  // Batch revoke / reissue go through the single batch endpoint
  // (one request, per-user results) instead of looping the
  // per-user endpoints from the browser.
  const runBatch = async (action: 'revoke' | 'reissue') => {
    const ids = [...sel]
    if (!ids.length) return
    if (action === 'revoke') {
      if (!(await confirm(t('批量吊销选中的 {n} 张证书？这些用户的客户端将立即断开，吊销不可恢复，只能重新签发证书后才能再次连接。', { n: ids.length }), { danger: true, ok: t('批量吊销') }))) return
    } else if (!(await confirm(t('批量重签选中的 {n} 张证书？旧证书立即吊销，用户需重新下载 .ovpn。', { n: ids.length }), { ok: t('批量重签') }))) return
    const res = await run(
      () => post<{ results: BatchResult[]; succeeded: number; failed: number }>('/openvpn/certs/batch', { action, userIds: ids }))
    if (res) {
      toast(t('批量操作完成：成功 {ok} 张，失败 {fail} 张', { ok: res.succeeded, fail: res.failed }), res.failed > 0)
      setBatchResults(res.results)
      setSel(new Set())
      afterMutation()
    }
  }

  // Disconnect one live session: the panel forwards the kill to the
  // node's openvpn daemon by (inbound, CN). Rows from old agents
  // carry no CN — there is nothing precise to kill, so they get no
  // button instead of a guess.
  const killSession = async (r: SessionRow) => {
    if (!r.cn) return
    if (!(await confirm(t('断开 {name} 的设备「{device}」（CN {cn}）在入站 {tag} 上的 OpenVPN 会话？只有这台设备会立即掉线，该用户的其他设备不受影响，之后可以重新连接。', { name: r.username || r.cn, device: sessionDeviceLabel(r), cn: r.cn, tag: r.inboundTag }), { danger: true, ok: t('断开会话') }))) return
    await run(async () => {
      await post('/openvpn/sessions/kill', { nodeId: r.nodeId, inboundId: r.inboundId, cn: r.cn })
      sessions.reload()
    }, t('会话已断开'))
  }

  const toggleInbound = async (inb: Inbound) => {
    const next = !(enabledOverride[inb.id] ?? inb.enabled)
    try {
      await put('/inbounds/' + inb.id, { ...inb, enabled: next, groupIds: undefined })
      setEnabledOverride((m) => ({ ...m, [inb.id]: next }))
    } catch (e) { toast(String(e), true) }
  }

  // Logs reuse the node-dimension core log endpoint: an openvpn
  // inbound's daemon is the openvpn core installed on its node.
  const openLogs = (inb: Inbound) => run(async () => {
    const node = nodes.find((n) => n.id === inb.nodeId)
    const core = node?.cores.find((c) => c.type === 'openvpn')
    if (!core) throw new Error(t('该节点未安装 OpenVPN 内核'))
    const r = await get<{ logs: string; error: string }>(`/cores/${core.id}/logs?lines=300`)
    setLogView({ title: `${inb.tag} · OpenVPN ${t('日志')}`, text: r.logs || r.error || t('（暂无日志）') })
  })

  // Certificates inside the 30-day warning window (design §11 Q7:
  // warn ahead, never silently auto-renew). The paged roster
  // response carries the full expiring set alongside the page.
  const expiring = roster.data?.expiring ?? []

  return (
    <>
      <PageHeader title={t('OpenVPN')} sub={t('远程接入 VPN 模块：面板统一 CA 签发用户证书，节点只跑开源 openvpn 守护进程；用户在用户中心下载 .ovpn 即可连接')}>
        <button className="btn md" type="button" disabled={busy} onClick={() => run(async () => download('/openvpn/support-bundle', 'polaris-openvpn-support.zip'), t('支持包已生成'))}>{t('生成支持包')}</button>
        <Link className="btn md" to="/inbounds">{t('去入站页新建')}</Link>
      </PageHeader>

      {summary.data && (
        <section className="card" style={{ paddingTop: 6, paddingBottom: 14 }}>
          <div className="tchart-sum" style={{ marginTop: 4 }}>
            <div><span>{t('OpenVPN 节点')}</span><b>{summary.data.nodes}</b></div>
            <div><span>{t('在线会话')}</span><b>{summary.data.sessions}</b></div>
            <div><span>{t('证书总数')}</span><b>{summary.data.certs}</b></div>
            <div><span>{t('30 天内到期')}</span><b style={summary.data.expiring > 0 ? { color: 'var(--warn)' } : undefined}>{summary.data.expiring}</b></div>
          </div>
        </section>
      )}

      {expiring.length > 0 && (
        <section className="card" style={{ borderColor: 'var(--warn)' }}>
          <h2 style={{ color: 'var(--warn)' }}>{t('证书即将到期')}</h2>
          <ul style={{ margin: 0, paddingLeft: 18 }}>
            {expiring.map((r) => (
              <li key={r.serial + r.userId}>{t('{name} 的证书将于 {date} 到期（剩余 {days} 天）', { name: r.username, date: date(r.expiresAt), days: daysLeft(r.expiresAt) ?? 0 })}</li>
            ))}
          </ul>
        </section>
      )}

      <div className="seg-mini" style={{ marginBottom: 12 }}>
        <button type="button" className={tab === 'main' ? 'on' : ''} onClick={() => setTab('main')}>{t('总览')}</button>
        <button type="button" className={tab === 'events' ? 'on' : ''} onClick={() => setTab('events')}>{t('事件历史')}</button>
      </div>

      {tab === 'main' && <>
      <section className="card">
        <h2>{t('CA 状态')}</h2>
        <VPNCASettings key={caEpoch} />
      </section>

      <section className="card flush scroll">
        <h2 style={{ padding: '16px 20px 0' }}>{t('OpenVPN 入站')}</h2>
        {inbounds.error && <div style={{ padding: '12px 20px 0' }}><div className="note bad" role="alert">{t('OpenVPN 入站加载失败，请重试')} <button className="link" type="button" disabled={inbounds.loading} onClick={inbounds.reload}>{t('重试')}</button></div></div>}
        {inbounds.data?.length === 0 ? <Empty>{t('还没有 OpenVPN 入站。在入站页新建入站时选择 OpenVPN 内核（节点需先安装 OpenVPN）。')}</Empty> : (
          <table className="rtable">
            <thead><tr><th>{t('名称')}</th><th>{t('节点')}</th><th>{t('端点')}</th><th>{t('协议')}</th><th>{t('认证')}</th><th>{t('静态 IP')}</th><th>{t('用户')}</th><th>{t('状态')}</th><th></th></tr></thead>
            <tbody>
              {inbounds.loading && !inbounds.data ? <SkelRows rows={4} cols={9} /> : (inbounds.data ?? []).map((inb) => {
                const host = nodeHost(inb.nodeId)
                const node = nodes.find((n) => n.id === inb.nodeId)
                const enabled = enabledOverride[inb.id] ?? inb.enabled
                const editTo = `/inbounds?node=${encodeURIComponent(inb.nodeId)}&inbound=${encodeURIComponent(inb.id)}`
                return (
                  <tr key={inb.id}>
                    <td className="rt-head" style={{ fontWeight: 500 }}>
                      <Link to={editTo}>{inb.tag}</Link>
                      {inb.remark && <span className="small mute"> {inb.remark}</span>}
                    </td>
                    <td data-label={t('节点')}>{inb.nodeName}</td>
                    <td data-label={t('端点')} className="mono">{host ? `${host}:${inb.port}` : `:${inb.port}`}</td>
                    <td data-label={t('协议')}>{inb.transport?.type === 'tcp' ? 'TCP' : 'UDP'}</td>
                    <td data-label={t('认证')}>{inb.protocol?.ovpnMode === 'certpass' ? t('证书 + 密码') : t('纯证书')}</td>
                    <td data-label={t('静态 IP')}>{inb.protocol?.ovpnStaticIp ? t('开') : t('关')}</td>
                    <td data-label={t('用户')} className="mono">{inb.userCount}</td>
                    <td data-label={t('状态')}>
                      <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
                        <Switch label={t('启用')} on={enabled} disabled={busy} onChange={() => toggleInbound(inb)} />
                        {enabled ? <span className="tag">{t('启用')}</span> : <span className="tag off">{t('禁用')}</span>}
                      </span>
                    </td>
                    <td className="rt-actions" style={{ textAlign: 'right' }}>
                      <Link className="link" to={editTo}>{t('编辑')}</Link>
                      <button className="link" type="button" style={{ marginLeft: 12 }} disabled={busy || !node?.connected} onClick={() => openLogs(inb)}>{t('日志')}</button>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        )}
      </section>

      <section className="card flush scroll">
        <h2 style={{ padding: '16px 20px 0' }}>{t('在线会话')}</h2>
        <div className="hint" style={{ padding: '0 20px' }}>{t('每 15 秒自动刷新；真实地址、连接时长与实时流量来自节点守护进程，旧版 Agent 的会话只显示虚拟 IP。')}</div>
        {sessions.error && <div style={{ padding: '12px 20px 0' }}><div className="note bad" role="alert">{t('在线会话加载失败，请重试')} <button className="link" type="button" disabled={sessions.loading} onClick={sessions.reload}>{t('重试')}</button></div></div>}
        {sessions.data?.length === 0 ? <Empty>{t('当前没有用户连接 OpenVPN 入站。')}</Empty> : (
          <table className="rtable">
            <thead><tr><th>{t('用户')}</th><th>{t('设备')}</th><th>{t('入站')}</th><th>{t('节点')}</th><th>{t('虚拟 IP')}</th><th>{t('真实地址')}</th><th>{t('连接时长')}</th><th>{t('上行')}</th><th>{t('下行')}</th><th>{t('实时网速')}</th><th>{t('最近活跃')}</th><th></th></tr></thead>
            <tbody>
              {sessions.loading && !sessions.data ? <SkelRows rows={3} cols={12} /> : (sessions.data ?? []).map((r) => (
                <tr key={r.userId + r.inboundId + r.virtualIp}>
                  <td className="rt-head" style={{ fontWeight: 500 }}>{r.username}
                    {r.email && <span className="small mute"> {r.email}</span>}
                    {r.cn && r.cn !== r.vpnUsername && <span className="small mute"> · {r.cn}</span>}
                  </td>
                  <td data-label={t('设备')}>{sessionDeviceLabel(r)}</td>
                  <td data-label={t('入站')}>{r.inboundTag}</td>
                  <td data-label={t('节点')}>{r.nodeName}</td>
                  <td data-label={t('虚拟 IP')} className="mono">{r.virtualIp}</td>
                  <td data-label={t('真实地址')} className="mono">{r.realAddr || '—'}</td>
                  <td data-label={t('连接时长')} className="mono">{r.durationSec !== undefined ? <span title={r.connectedSince ? datetime(r.connectedSince) : undefined}>{uptime(r.durationSec)}</span> : '—'}</td>
                  <td data-label={t('上行')} className="mono">{r.bytesIn !== undefined ? bytes(r.bytesIn) : '—'}</td>
                  <td data-label={t('下行')} className="mono">{r.bytesOut !== undefined ? bytes(r.bytesOut) : '—'}</td>
                  <td data-label={t('实时网速')} className="mono">{r.upBps !== undefined ? <>↓ {bps(r.downBps ?? 0)} · ↑ {bps(r.upBps)}</> : '—'}</td>
                  <td data-label={t('最近活跃')} className="mono">{ago(r.lastSeen)}</td>
                  <td className="rt-actions" style={{ textAlign: 'right' }}>
                    {r.cn && <button className="link" type="button" style={{ color: 'var(--bad)' }} disabled={busy} onClick={() => killSession(r)}>{t('断开')}</button>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>

      <section className="card">
        <div className="ctitle">
          <span>{t('流量')}</span>
          <span style={{ display: 'inline-flex', gap: 8, alignItems: 'center' }}>
            <select className="input" style={{ width: 'auto' }} value={tUser} onChange={(e) => setTUser(e.target.value)} aria-label={t('全部用户')}>
              <option value="">{t('全部用户')}</option>
              {(traffic.data?.users ?? []).map((u) => <option key={u.userId} value={u.userId}>{u.username}</option>)}
            </select>
            <span className="seg-mini">{[7, 30, 90].map((n) => <button key={n} type="button" className={tDays === n ? 'on' : ''} onClick={() => setTDays(n)}>{t('{n} 天', { n })}</button>)}</span>
          </span>
        </div>
        <div className="hint" style={{ marginTop: 6 }}>{t('入站维度自本版本起记录：上线前的 OpenVPN 流量没有按入站拆分，只能按用户在统计页看总量，数据并未丢失。')}</div>
        {tTotal === 0 ? <Empty>{t('所选范围内还没有按入站记录的流量。')}</Empty> : (
          <>
            <div className="tchart-sum" style={{ marginTop: 8 }}>
              <div><span>{t('合计')}</span><b>{bytes(tTotal)}</b></div>
              <div><span><i style={{ background: 'var(--pri)' }} />{t('下行')}</span><b>{bytes((traffic.data?.daily ?? []).reduce((a, p) => a + p.down, 0))}</b></div>
              <div><span><i style={{ background: 'var(--warn)' }} />{t('上行')}</span><b>{bytes((traffic.data?.daily ?? []).reduce((a, p) => a + p.up, 0))}</b></div>
              {tInbound && <div><span>{t('入站')}</span><b>{(traffic.data?.inbounds ?? []).find((i) => i.inboundId === tInbound)?.tag || tInbound}</b></div>}
            </div>
            <div style={{ marginTop: 8 }}><StackedBars pts={tPts} fmt={bytes} height={190} /></div>
          </>
        )}
      </section>

      <section className="card flush scroll">
        <h2 style={{ padding: '16px 20px 0' }}>{t('按入站汇总')}</h2>
        <div className="hint" style={{ padding: '0 20px' }}>{t('点入站行按该入站看趋势与 Top 用户，再点一次取消。')}</div>
        {(traffic.data?.inbounds ?? []).length === 0 ? <Empty>{t('所选范围内还没有按入站记录的流量。')}</Empty> : (
          <table className="rtable">
            <thead><tr><th>{t('入站')}</th><th>{t('节点')}</th><th>{t('上行')}</th><th>{t('下行')}</th><th>{t('合计')}</th></tr></thead>
            <tbody>
              {(traffic.data?.inbounds ?? []).map((r) => (
                <tr key={r.inboundId} onClick={() => setTInbound(tInbound === r.inboundId ? '' : r.inboundId)} style={{ cursor: 'pointer', fontWeight: tInbound === r.inboundId ? 600 : undefined }}>
                  <td className="rt-head">{r.tag || r.inboundId}{tInbound === r.inboundId && <span className="tag" style={{ marginLeft: 8 }}>{t('已选')}</span>}</td>
                  <td data-label={t('节点')}>{r.nodeName}</td>
                  <td data-label={t('上行')} className="mono">{bytes(r.up)}</td>
                  <td data-label={t('下行')} className="mono">{bytes(r.down)}</td>
                  <td data-label={t('合计')} className="mono">{bytes(r.up + r.down)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        {(traffic.data?.topUsers ?? []).length > 0 && (
          <>
            <h2 style={{ padding: '16px 20px 0' }}>{tInbound ? t('该入站 Top 用户') : t('Top 用户')}</h2>
            <table className="rtable">
              <thead><tr><th>{t('用户')}</th><th>{t('上行')}</th><th>{t('下行')}</th><th>{t('合计')}</th></tr></thead>
              <tbody>
                {(traffic.data?.topUsers ?? []).map((r) => (
                  <tr key={r.userId}>
                    <td className="rt-head" style={{ fontWeight: 500 }}>{r.username || r.userId}</td>
                    <td data-label={t('上行')} className="mono">{bytes(r.up)}</td>
                    <td data-label={t('下行')} className="mono">{bytes(r.down)}</td>
                    <td data-label={t('合计')} className="mono">{bytes(r.up + r.down)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </>
        )}
      </section>

      <section className="card flush scroll">
        <h2 style={{ padding: '16px 20px 0' }}>{t('证书名册')}</h2>
        <div style={{ padding: '0 20px' }}>
          <Toolbar label={t('证书名册')}>
            <input className="input search" style={{ width: 'auto' }} placeholder={t('搜索用户 / VPN 用户名 / 序列号')} value={q} onChange={(e) => setQ(e.target.value)} aria-label={t('搜索证书')} />
            <PageSizeSelect value={pageSize} onChange={setPageSize} />
            <select className="input" style={{ width: 'auto', minHeight: 34 }} value={statusFilter} onChange={(e) => setStatusFilter(e.target.value as typeof statusFilter)} aria-label={t('状态')}>
              <option value="all">{t('全部状态')}</option>
              <option value="active">{t('有效')}</option>
              <option value="revoked">{t('已吊销')}</option>
              <option value="expiring">{t('即将到期')}</option>
            </select>
            <select className="input" style={{ width: 'auto', minHeight: 34 }} value={sortBy} onChange={(e) => setSortBy(e.target.value as typeof sortBy)} aria-label={t('排序')}>
              <option value="issued">{t('按签发日排序')}</option>
              <option value="expiry">{t('按到期日排序')}</option>
            </select>
            <span className="small mute">{t('共 {n} 张', { n: rosterTotal })}</span>
            {sel.size > 0 && <span className="small mute">{t('已选 {n} 张', { n: sel.size })}</span>}
            <button className="btn sm" type="button" disabled={busy || sel.size === 0} onClick={() => runBatch('reissue')}>{t('批量重签')}</button>
            <button className="btn sm danger" type="button" disabled={busy || sel.size === 0} onClick={() => runBatch('revoke')}>{t('批量吊销')}</button>
          </Toolbar>
        </div>
        {roster.error && <div style={{ padding: '12px 20px 0' }}><div className="note bad" role="alert">{t('证书名册加载失败，请重试')} <button className="link" type="button" disabled={roster.loading} onClick={roster.reload}>{t('重试')}</button></div></div>}
        {roster.data && rosterTotal === 0 && !q && statusFilter === 'all' ? <Empty>{t('还没有签发过 OpenVPN 证书。在用户抽屉里给用户签发，或让用户在用户中心下载 .ovpn（首次下载自动签发）。')}</Empty> : (
          <table className="rtable">
            <thead><tr>
              <th style={{ width: 32 }}>
                <input type="checkbox" aria-label={t('全选')} checked={selectable.length > 0 && selectable.every((r) => sel.has(r.userId))}
                  onChange={(e) => setSel(e.target.checked ? new Set(selectable.map((r) => r.userId)) : new Set())} />
              </th>
              <th>{t('用户')}</th><th>{t('VPN 用户名')}</th><th>{t('设备')}</th><th>{t('序列号')}</th><th>{t('状态')}</th><th>{t('签发')}</th><th>{t('到期')}</th><th>{t('可用入站')}</th><th></th></tr></thead>
            <tbody>
              {roster.loading && !roster.data ? <SkelRows rows={5} cols={10} /> : rows.length === 0 ? (
                <tr><td colSpan={10} className="mute" style={{ textAlign: 'center' }}>{t('没有匹配的证书')}</td></tr>
              ) : rows.map((r) => (
                <tr key={r.id || r.serial + r.userId}>
                  <td className="rt-check">
                    {r.status === 'active' && !r.deviceId && <input type="checkbox" aria-label={t('选择 {name} 的证书', { name: r.username })} checked={sel.has(r.userId)} onChange={(e) => toggleSel(r.userId, e.target.checked)} />}
                  </td>
                  <td className="rt-head" style={{ fontWeight: 500 }}>{r.username}
                    {r.email && <span className="small mute"> {r.email}</span>}
                  </td>
                  <td data-label={t('VPN 用户名')} className="mono">{r.vpnUsername}</td>
                  <td data-label={t('设备')}>{r.deviceName || (r.deviceId ? t('未命名设备') : t('默认设备'))}{r.deviceId && <span className="small mute mono"> · ~{r.deviceId}</span>}</td>
                  <td data-label={t('序列号')} className="mono" title={r.serial}>{r.serial.slice(0, 12)}…</td>
                  <td data-label={t('状态')}>{r.status === 'active' ? <span className="tag">{statusLabel[r.status]}</span> : <span className="tag off">{statusLabel[r.status]}</span>}</td>
                  <td data-label={t('签发')} className="mono">{date(r.issuedAt)}</td>
                  <td data-label={t('到期')} className="mono">{date(r.expiresAt)}</td>
                  <td data-label={t('可用入站')} className="mono">{r.inboundCount}</td>
                  <td className="rt-actions" style={{ textAlign: 'right' }}>
                    {r.status === 'active' && <>
                      <button className="link" type="button" disabled={busy} onClick={() => openDlModal(r)}>{t('下载 .ovpn')}</button>
                      <button className="link" type="button" style={{ marginLeft: 12 }} disabled={busy} onClick={() => openLinkModal(r)}>{t('生成一次性链接')}</button>
                      <button className="link" type="button" style={{ marginLeft: 12 }} disabled={busy} onClick={async () => {
                        if (await confirm(t('给 {name} 重签证书？旧证书立即吊销，用户需重新下载 .ovpn。', { name: r.username })))
                          run(async () => { await post(`/users/${r.userId}/ovpn-cert/reissue`, { certId: r.id }); afterMutation() }, t('证书已重签'))
                      }}>{t('重签')}</button>
                      <button className="link" type="button" style={{ color: 'var(--bad)', marginLeft: 12 }} disabled={busy} onClick={async () => {
                        if (await confirm(t('吊销 {name} 的 OpenVPN 证书？该用户将立即无法连接。', { name: r.username }), { danger: true }))
                          run(async () => { await del(`/users/${r.userId}/ovpn-cert`, { certId: r.id }); afterMutation() }, t('证书已吊销'))
                      }}>{t('吊销')}</button>
                    </>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        {rosterTotal > pageSize && (
          <div className="row" style={{ padding: '10px 20px' }}>
            <span className="small mute">{t('第 {from}–{to} 个，共 {total} 个', { from: rpage * pageSize + 1, to: Math.min(rosterTotal, (rpage + 1) * pageSize), total: rosterTotal })}</span>
            <GlassButton size="sm" disabled={rpage === 0} onClick={() => setRpage(rpage - 1)}>{t('上一页')}</GlassButton>
            <GlassButton size="sm" disabled={(rpage + 1) * pageSize >= rosterTotal} onClick={() => setRpage(rpage + 1)}>{t('下一页')}</GlassButton>
          </div>
        )}
      </section>
      </>}

      {tab === 'events' && (
      <section className="card flush scroll">
        <h2 style={{ padding: '16px 20px 0' }}>{t('事件历史')}</h2>
        <div className="hint" style={{ padding: '0 20px' }}>{t('连接、断开与认证失败事件，保留 30 天。认证失败会记下尝试的用户名与来源 IP——节点守护进程的管理接口看不到失败的密码验证，失败记录来自节点上的认证钩子。')}</div>
        <div style={{ padding: '0 20px' }}>
          <Toolbar label={t('事件历史')}>
            <input className="input search" style={{ width: 'auto' }} placeholder={t('搜索用户 / CN / 来源 IP')} value={evQ} onChange={(e) => setEvQ(e.target.value)} aria-label={t('搜索事件')} />
            <select className="input" style={{ width: 'auto', minHeight: 34 }} value={evKind} onChange={(e) => setEvKind(e.target.value as typeof evKind)} aria-label={t('事件类型')}>
              <option value="">{t('全部类型')}</option>
              <option value="connect">{t('连接')}</option>
              <option value="disconnect">{t('断开')}</option>
              <option value="auth_failed">{t('认证失败')}</option>
              <option value="locked">{t('已锁定')}</option>
            </select>
            <select className="input" style={{ width: 'auto', minHeight: 34 }} value={evInbound} onChange={(e) => setEvInbound(e.target.value)} aria-label={t('入站')}>
              <option value="">{t('全部入站')}</option>
              {(inbounds.data ?? []).map((inb) => <option key={inb.id} value={inb.id}>{inb.tag}</option>)}
            </select>
            <input className="input" style={{ width: 'auto' }} type="datetime-local" value={evFrom} onChange={(e) => setEvFrom(e.target.value)} aria-label={t('起始时间')} />
            <input className="input" style={{ width: 'auto' }} type="datetime-local" value={evTo} onChange={(e) => setEvTo(e.target.value)} aria-label={t('结束时间')} />
            <PageSizeSelect value={pageSize} onChange={setPageSize} />
            <span className="small mute">{t('共 {n} 条', { n: evTotal })}</span>
            <button className="btn sm" type="button" disabled={busy || evTotal === 0} onClick={() => run(async () => download(`/openvpn/events.csv${evQuery ? `?${evQuery}` : ''}`, 'openvpn-events.csv'), t('已导出'))}>{t('导出 CSV')}</button>
          </Toolbar>
        </div>
        {events.error && <div style={{ padding: '12px 20px 0' }}><div className="note bad" role="alert">{t('事件历史加载失败，请重试')} <button className="link" type="button" disabled={events.loading} onClick={events.reload}>{t('重试')}</button></div></div>}
        {events.data && evTotal === 0 ? <Empty>{t('所选范围内没有事件。')}</Empty> : (
          <table className="rtable">
            <thead><tr><th>{t('时间')}</th><th>{t('类型')}</th><th>{t('用户')}</th><th>{t('CN')}</th><th>{t('入站')}</th><th>{t('节点')}</th><th>{t('来源 IP')}</th><th>{t('虚拟 IP')}</th><th>{t('上行')}</th><th>{t('下行')}</th></tr></thead>
            <tbody>
              {events.loading && !events.data ? <SkelRows rows={5} cols={10} /> : evRows.map((r) => (
                <tr key={r.id}>
                  <td className="rt-head mono">{datetime(r.at)}</td>
                  <td data-label={t('类型')}>{r.kind === 'auth_failed' || r.kind === 'locked'
                    ? <span className="tag off" style={{ color: 'var(--bad)' }}>{eventKindLabel[r.kind]}{r.kind === 'locked' && r.lockedUntil ? t('（至 {t}）', { t: datetime(r.lockedUntil) }) : ''}</span>
                    : <span className="tag">{eventKindLabel[r.kind]}</span>}</td>
                  <td data-label={t('用户')}>{r.username || '—'}</td>
                  <td data-label={t('CN')} className="mono">{r.cn}</td>
                  <td data-label={t('入站')}>{r.inboundTag || r.inboundId || '—'}</td>
                  <td data-label={t('节点')}>{r.nodeName || r.nodeId || '—'}</td>
                  <td data-label={t('来源 IP')} className="mono">{r.remoteIp || '—'}</td>
                  <td data-label={t('虚拟 IP')} className="mono">{r.virtualIp || '—'}</td>
                  <td data-label={t('上行')} className="mono">{r.kind === 'disconnect' ? bytes(r.bytesIn) : '—'}</td>
                  <td data-label={t('下行')} className="mono">{r.kind === 'disconnect' ? bytes(r.bytesOut) : '—'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        {evTotal > pageSize && (
          <div className="row" style={{ padding: '10px 20px' }}>
            <span className="small mute">{t('第 {from}–{to} 个，共 {total} 个', { from: evPage * pageSize + 1, to: Math.min(evTotal, (evPage + 1) * pageSize), total: evTotal })}</span>
            <GlassButton size="sm" disabled={evPage === 0} onClick={() => setEvPage(evPage - 1)}>{t('上一页')}</GlassButton>
            <GlassButton size="sm" disabled={(evPage + 1) * pageSize >= evTotal} onClick={() => setEvPage(evPage + 1)}>{t('下一页')}</GlassButton>
          </div>
        )}
      </section>
      )}

      {dlRow && (
        <Modal title={t('管理员代下载')} onClose={() => setDlRow(null)} footer={<>
          <GlassButton size="md" onClick={() => setDlRow(null)}>{t('取消')}</GlassButton>
          <GlassButton size="md" material="tinted" disabled={busy || !dlInbound} onClick={doDownload}>{t('下载')}</GlassButton>
        </>}>
          <p style={{ marginTop: 0 }}>{t('为 {name} 下载 .ovpn 配置', { name: dlRow.username })}</p>
          <div className="note bad" role="alert">{t('该文件包含该用户的私钥，拿到文件的人即可用这台设备的身份连接 VPN。请只通过可信渠道交给用户本人，不要留存或转发给第三方。')}</div>
          <div style={{ marginTop: 12 }}>
            <label className="lbl" htmlFor="ovpn-dl-inbound">{t('选择入站')}</label>
            <select id="ovpn-dl-inbound" className="input" value={dlInbound} onChange={(e) => setDlInbound(e.target.value)}>
              {(inbounds.data ?? []).map((inb) => <option key={inb.id} value={inb.id}>{inb.tag}</option>)}
            </select>
          </div>
          <p className="hint">{t('下载内容与用户在用户中心自助下载的完全一致；每次代下载都会记入审计日志（操作管理员、目标用户、设备与入站）。用户对所选入站没有使用权时会被直接拒绝。')}</p>
        </Modal>
      )}

      {linkRow && (
        <Modal title={t('一次性下载链接')} onClose={() => { setLinkRow(null); setLinkResult(null) }} footer={linkResult
          ? <GlassButton size="md" onClick={() => { setLinkRow(null); setLinkResult(null) }}>{t('完成')}</GlassButton>
          : <>
            <GlassButton size="md" onClick={() => setLinkRow(null)}>{t('取消')}</GlassButton>
            <GlassButton size="md" material="tinted" disabled={busy || !linkInbound} onClick={mintLink}>{t('生成链接')}</GlassButton>
          </>}>
          {!linkResult ? (
            <>
              <p style={{ marginTop: 0 }}>{t('为 {name} 生成一次性下载链接', { name: linkRow.username })}</p>
              <div>
                <label className="lbl" htmlFor="ovpn-link-inbound">{t('选择入站')}</label>
                <select id="ovpn-link-inbound" className="input" value={linkInbound} onChange={(e) => setLinkInbound(e.target.value)}>
                  {(inbounds.data ?? []).map((inb) => <option key={inb.id} value={inb.id}>{inb.tag}</option>)}
                </select>
              </div>
              <p className="hint">{t('链接绑定这张证书与所选入站，5 分钟内有效、只能成功下载一次；生成新链接会作废同一用户、同一入站、同一设备尚未使用的旧链接。用户对所选入站没有使用权时会被直接拒绝。')}</p>
            </>
          ) : (
            <>
              <div className="note bad" role="alert">{t('链接只显示这一次：服务端只保存链接的哈希，关掉弹窗后无法再查看，丢失后重新生成一条即可（旧的会被作废）。')}</div>
              <p className="hint">{t('这条链接等同于该用户的 .ovpn 下载凭证，拿到链接的人在有效期内可下载一次配置，请只通过可信渠道转发给用户本人。')}</p>
              <div>
                <label className="lbl" htmlFor="ovpn-link-url">{t('有效期至 {time}', { time: datetime(linkResult.expiresAt) })}</label>
                <span style={{ display: 'flex', gap: 8 }}>
                  <input id="ovpn-link-url" className="input mono" readOnly value={linkResult.url} onFocus={(e) => e.target.select()} />
                  <GlassButton size="md" onClick={async () => { try { await copyText(linkResult.url); toast(t('已复制')) } catch { toast(t('复制失败，请手动复制：'), true) } }}>{t('复制链接')}</GlassButton>
                </span>
              </div>
            </>
          )}
        </Modal>
      )}

      {logView && (
        <Modal wide title={logView.title} onClose={() => setLogView(null)} footer={<GlassButton size="md" onClick={() => setLogView(null)}>{t('关闭')}</GlassButton>}>
          <pre className="mono" style={{ maxHeight: '60vh', overflow: 'auto', margin: 0, fontSize: 12, whiteSpace: 'pre-wrap' }}>{logView.text}</pre>
        </Modal>
      )}

      {batchResults && (
        <Modal title={t('批量操作结果')} onClose={() => setBatchResults(null)} footer={<GlassButton size="md" onClick={() => setBatchResults(null)}>{t('关闭')}</GlassButton>}>
          <ul style={{ margin: 0, paddingLeft: 18 }}>
            {batchResults.map((r) => (
              <li key={r.userId}>
                {r.username || r.userId}：{r.ok
                  ? <span className="tag">{t('处理成功')}</span>
                  : <span style={{ color: 'var(--bad)' }}>{r.error || t('失败')}</span>}
              </li>
            ))}
          </ul>
        </Modal>
      )}
    </>
  )
}
