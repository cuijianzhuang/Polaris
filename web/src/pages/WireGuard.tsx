import { useMemo, useState } from 'react'
import { Link } from 'react-router-dom'
import { del, download, get, post } from '../api'
import { useNodes } from '../App'
import { StackedBars } from '../components/Charts'
import { GlassButton } from '../components/glass'
import { PageSizeSelect, usePageSize } from '../components/PageSize'
import { copyText, Empty, Modal, PageHeader, Toolbar, useAction, useConfirm, useLoad, usePoll } from '../components/ui'
import { ago, bps, bytes, date } from '../format'
import { t } from '../i18n'
import type { Inbound } from '../types'

// The WireGuard module page (design wireguard-mesh §7): every
// wireguard inbound across nodes, the live peer sessions and the
// per-inbound traffic (batch 2), and the panel-wide peer roster —
// one row per device key with its pinned tunnel addresses. Per-user
// issuance lives in the user drawer; the roster covers download /
// one-time link / reissue / revoke.

type PeerRow = {
  userId: string; username: string; email: string
  deviceId?: string; deviceName?: string
  pubKey: string; fingerprint: string
  // keySource: 'panel' | 'client' (self-built client: no .conf
  // exists panel-side, reissue happens on the device).
  keySource?: string
  status: 'active' | 'revoked'
  issuedAt: string; revokedAt?: string | null
  addresses: { inboundId: string; inboundTag: string; ip: string }[]
  inboundCount: number
}

const statusLabel: Record<PeerRow['status'], string> = {
  active: t('有效'),
  revoked: t('已吊销'),
}

type SessionRow = {
  userId: string; username: string; email: string
  inboundId: string; inboundTag: string; nodeId: string; nodeName: string
  virtualIp: string; realAddr: string; pubKey: string; fingerprint: string
  bytesIn: number; bytesOut: number; upBps?: number; downBps?: number
  lastHandshake: string; lastSeen: string
  // Device attribution by public-key lookup: both keys are present
  // only when the panel could attribute the session to a device —
  // deviceId "" is the default device, so presence, not value, is
  // the signal; unattributed rows render "—".
  deviceId?: string; deviceName?: string
}

// Session device label, same wording as the OpenVPN page.
function sessionDeviceLabel(r: SessionRow): string {
  if (r.deviceId === undefined) return '—'
  if (!r.deviceId) return r.deviceName || t('默认设备')
  return `${r.deviceName || t('未命名设备')} · ~${r.deviceId}`
}

type TrafficResp = {
  days: number; from: string; to: string
  daily: { day: string; up: number; down: number }[]
  inbounds: { inboundId: string; tag: string; nodeId: string; nodeName: string; up: number; down: number }[]
  topUsers: { userId: string; username: string; up: number; down: number }[]
  users: { userId: string; username: string }[]
}

function SkelRows({ rows, cols }: { rows: number; cols: number }) {
  return Array.from({ length: rows }, (_, i) => (
    <tr key={i} aria-hidden="true">
      {Array.from({ length: cols }, (_, j) => (
        <td key={j}><span className="skeleton" style={{ width: j === 0 ? '72%' : '52%', opacity: 1 - i * 0.12 }} /></td>
      ))}
    </tr>
  ))
}

export default function WireGuard() {
  const { nodes } = useNodes()
  const inbounds = useLoad((signal) => get<Inbound[]>('/inbounds?core=wireguard', signal))
  const summary = useLoad((signal) => get<{ inbounds: number; nodes: number; peers: number; revoked: number; devices: number; sessions: number }>('/wireguard/summary', signal))
  const sessions = useLoad((signal) => get<SessionRow[]>('/wireguard/sessions', signal))
  // Live blocks poll on the site's usual live cadence (15s):
  // usePoll pauses while the tab is hidden and refreshes on return;
  // a failed poll keeps the data already on screen.
  usePoll(summary.reload, 15000)
  usePoll(sessions.reload, 15000)
  usePoll(inbounds.reload, 15000)
  // Traffic section: per-inbound dimension, 30 days by default.
  const [tDays, setTDays] = useState(30)
  const [tUser, setTUser] = useState('')
  const [tInbound, setTInbound] = useState('')
  const traffic = useLoad((signal) => get<TrafficResp>(
    `/wireguard/traffic?days=${tDays}${tUser ? `&user=${encodeURIComponent(tUser)}` : ''}${tInbound ? `&inbound=${encodeURIComponent(tInbound)}` : ''}`, signal),
    [tDays, tUser, tInbound])
  const tPts = useMemo(() => (traffic.data?.daily ?? []).map((p) => {
    const [, m, dd] = p.day.split('-')
    return { label: `${+m}/${+dd}`, tip: p.day, up: p.up, down: p.down }
  }), [traffic.data])
  const tTotal = (traffic.data?.daily ?? []).reduce((a, p) => a + p.up + p.down, 0)
  const { busy, run } = useAction()
  const confirm = useConfirm()
  const [pageSize, setPageSize] = usePageSize()
  const [q, setQ] = useState('')
  const [statusFilter, setStatusFilter] = useState<'all' | 'active' | 'revoked'>('all')
  const [page, setPage] = useState(0)
  const roster = useLoad((signal) => get<{ peers: PeerRow[]; total: number }>(
    `/wireguard/peers?limit=${pageSize}&offset=${page * pageSize}${q ? `&q=${encodeURIComponent(q)}` : ''}${statusFilter !== 'all' ? `&status=${statusFilter}` : ''}`, signal),
    [q, statusFilter, page, pageSize])
  const rows = roster.data?.peers ?? []
  const total = roster.data?.total ?? 0

  // Download / link modal state: one peer + chosen inbound (+ mode
  // for downloads).
  const [dlRow, setDlRow] = useState<PeerRow | null>(null)
  const [dlInbound, setDlInbound] = useState('')
  const [dlMode, setDlMode] = useState<'' | 'mesh' | 'full'>('')
  const [linkRow, setLinkRow] = useState<PeerRow | null>(null)
  const [linkInbound, setLinkInbound] = useState('')
  const [linkURL, setLinkURL] = useState('')

  const nodeName = (id: string) => nodes.find((x) => x.id === id)?.name ?? id
  const nodeHost = (id: string) => {
    const n = nodes.find((x) => x.id === id)
    return n?.domain || n?.publicIpv4 || n?.address || ''
  }
  const afterMutation = () => { roster.reload(); summary.reload() }
  const label = (r: PeerRow) => r.deviceName || (r.deviceId ? t('未命名设备') : t('默认设备'))

  const doDownload = async () => {
    if (!dlRow || !dlInbound) return
    const tag = inbounds.data?.find((i) => i.id === dlInbound)?.tag ?? 'wireguard'
    const name = tag.replace(/[^a-zA-Z0-9-_]/g, '-') + '.conf'
    const mode = dlMode ? `&mode=${dlMode}` : ''
    const ok = await run(async () => {
      await download(`/wireguard/peers/download?userId=${encodeURIComponent(dlRow.userId)}&inboundId=${encodeURIComponent(dlInbound)}&deviceId=${encodeURIComponent(dlRow.deviceId ?? '')}${mode}`, name)
      return true
    }, t('已下载'))
    if (ok) setDlRow(null)
  }

  const doLink = async () => {
    if (!linkRow || !linkInbound) return
    const out = await run(async () => post<{ url: string }>('/wireguard/peers/token-link', {
      userId: linkRow.userId, inboundId: linkInbound, deviceId: linkRow.deviceId ?? '',
    }), t('链接已生成'))
    if (out) setLinkURL(out.url)
  }

  return (
    <>
      <PageHeader title={t('WireGuard 组网')} sub={t('原生 WireGuard 组网入站：面板按设备签发密钥对与预共享密钥，用户导入 .conf 即可接入；设备与 OpenVPN 共用同一设备上限')}>
        <Link className="btn md" to="/inbounds">{t('去入站页新建')}</Link>
      </PageHeader>

      {summary.data && (
        <section className="card" style={{ paddingTop: 6, paddingBottom: 14 }}>
          <div className="tchart-sum" style={{ marginTop: 4 }}>
            <div><span>{t('WireGuard 节点')}</span><b>{summary.data.nodes}</b></div>
            <div><span>{t('WireGuard 入站')}</span><b>{summary.data.inbounds}</b></div>
            <div><span>{t('在线会话')}</span><b>{summary.data.sessions}</b></div>
            <div><span>{t('有效密钥')}</span><b>{summary.data.peers}</b></div>
            <div><span>{t('设备')}</span><b>{summary.data.devices}</b></div>
            <div><span>{t('已吊销')}</span><b>{summary.data.revoked}</b></div>
          </div>
        </section>
      )}

      <section className="card flush scroll">
        <h2 style={{ padding: '16px 20px 0' }}>{t('WireGuard 入站')}</h2>
        {inbounds.error && <div style={{ padding: '12px 20px 0' }}><div className="note bad" role="alert">{t('WireGuard 入站加载失败，请重试')} <button className="link" type="button" disabled={inbounds.loading} onClick={inbounds.reload}>{t('重试')}</button></div></div>}
        {inbounds.data?.length === 0 ? <Empty>{t('还没有 WireGuard 入站。在入站页新建入站时选择 WireGuard 协议（节点需先在内核页启用 WireGuard）。')}</Empty> : (
          <table className="rtable">
            <thead><tr><th>{t('名称')}</th><th>{t('节点')}</th><th>{t('端点')}</th><th>{t('地址池')}</th><th>{t('MTU')}</th><th>{t('默认模式')}</th><th>{t('服务端公钥')}</th><th>{t('状态')}</th></tr></thead>
            <tbody>
              {inbounds.loading && !inbounds.data ? <SkelRows rows={3} cols={8} /> : (inbounds.data ?? []).map((inb) => (
                <tr key={inb.id}>
                  <td className="rt-head" style={{ fontWeight: 500 }}>{inb.tag}</td>
                  <td data-label={t('节点')}>{nodeName(inb.nodeId)}</td>
                  <td data-label={t('端点')} className="mono">{nodeHost(inb.nodeId)}:{inb.port}</td>
                  <td data-label={t('地址池')} className="mono">{inb.protocol.vpnPoolV4 ?? ''}</td>
                  <td data-label={t('MTU')} className="mono">{inb.protocol.wgMtu || 1280}</td>
                  <td data-label={t('默认模式')}>{inb.protocol.wgFullTunnel ? t('全隧道') : t('组网')}</td>
                  <td data-label={t('服务端公钥')} className="mono" title={inb.protocol.wgServerPublicKey ?? ''}>{(inb.protocol.wgServerPublicKey ?? '').slice(0, 12)}…</td>
                  <td data-label={t('状态')}>{inb.enabled ? <span className="tag">{t('启用')}</span> : <span className="tag off">{t('停用')}</span>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>

      <section className="card flush scroll">
        <h2 style={{ padding: '16px 20px 0' }}>{t('在线会话')}</h2>
        <div className="hint" style={{ padding: '0 20px' }}>{t('每 15 秒自动刷新；隧道地址、真实端点与本次累计来自节点内核的对等表，在线按最近握手在 180 秒内判定。')}</div>
        {sessions.error && <div style={{ padding: '12px 20px 0' }}><div className="note bad" role="alert">{t('在线会话加载失败，请重试')} <button className="link" type="button" disabled={sessions.loading} onClick={sessions.reload}>{t('重试')}</button></div></div>}
        {sessions.data?.length === 0 ? <Empty>{t('当前没有设备连接 WireGuard 入站。')}</Empty> : (
          <table className="rtable">
            <thead><tr><th>{t('用户')}</th><th>{t('设备')}</th><th>{t('入站')}</th><th>{t('节点')}</th><th>{t('隧道地址')}</th><th>{t('真实端点')}</th><th>{t('上行')}</th><th>{t('下行')}</th><th>{t('实时网速')}</th><th>{t('最近握手')}</th></tr></thead>
            <tbody>
              {sessions.loading && !sessions.data ? <SkelRows rows={3} cols={10} /> : (sessions.data ?? []).map((r) => (
                <tr key={r.userId + r.inboundId + r.pubKey}>
                  <td className="rt-head" style={{ fontWeight: 500 }}>{r.username}
                    {r.email && <span className="small mute"> {r.email}</span>}
                  </td>
                  <td data-label={t('设备')}>{sessionDeviceLabel(r)}</td>
                  <td data-label={t('入站')}>{r.inboundTag}</td>
                  <td data-label={t('节点')}>{r.nodeName}</td>
                  <td data-label={t('隧道地址')} className="mono">{r.virtualIp}</td>
                  <td data-label={t('真实端点')} className="mono">{r.realAddr || '—'}</td>
                  <td data-label={t('上行')} className="mono">{bytes(r.bytesIn)}</td>
                  <td data-label={t('下行')} className="mono">{bytes(r.bytesOut)}</td>
                  <td data-label={t('实时网速')} className="mono">{r.upBps !== undefined ? <>↓ {bps(r.downBps ?? 0)} · ↑ {bps(r.upBps)}</> : '—'}</td>
                  <td data-label={t('最近握手')} className="mono">{ago(r.lastHandshake)}</td>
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
        <div className="hint" style={{ marginTop: 6 }}>{t('WireGuard 流量按对等端（设备）计量并入套餐额度；这里只含按入站记录的部分，本功能上线前的流量没有入站拆分。')}</div>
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
        <h2 style={{ padding: '16px 20px 0' }}>{t('设备密钥名册')}</h2>
        <div style={{ padding: '0 20px' }}>
          <Toolbar label={t('设备密钥名册')}>
            <input className="input search" style={{ width: 'auto' }} placeholder={t('搜索用户 / 设备名 / 公钥 / 指纹')} value={q} onChange={(e) => { setQ(e.target.value); setPage(0) }} aria-label={t('搜索密钥')} />
            <PageSizeSelect value={pageSize} onChange={setPageSize} />
            <select className="input" style={{ width: 'auto', minHeight: 34 }} value={statusFilter} onChange={(e) => { setStatusFilter(e.target.value as typeof statusFilter); setPage(0) }} aria-label={t('状态')}>
              <option value="all">{t('全部状态')}</option>
              <option value="active">{t('有效')}</option>
              <option value="revoked">{t('已吊销')}</option>
            </select>
            <span className="small mute">{t('共 {n} 条', { n: total })}</span>
          </Toolbar>
        </div>
        {roster.error && <div style={{ padding: '12px 20px 0' }}><div className="note bad" role="alert">{t('设备密钥名册加载失败，请重试')} <button className="link" type="button" disabled={roster.loading} onClick={roster.reload}>{t('重试')}</button></div></div>}
        {roster.data && total === 0 && !q && statusFilter === 'all' ? <Empty>{t('还没有签发过 WireGuard 密钥。在用户抽屉里给用户签发，或让用户在用户中心下载 .conf（首次下载自动签发）。')}</Empty> : (
          <table className="rtable">
            <thead><tr>
              <th>{t('用户')}</th><th>{t('设备')}</th><th>{t('公钥指纹')}</th><th>{t('隧道地址')}</th><th>{t('状态')}</th><th>{t('签发')}</th><th>{t('可用入站')}</th><th></th></tr></thead>
            <tbody>
              {roster.loading && !roster.data ? <SkelRows rows={5} cols={8} /> : rows.length === 0 ? (
                <tr><td colSpan={8} className="mute" style={{ textAlign: 'center' }}>{t('没有匹配的密钥')}</td></tr>
              ) : rows.map((r) => (
                <tr key={r.userId + ':' + (r.deviceId ?? '')}>
                  <td className="rt-head" style={{ fontWeight: 500 }}>{r.username}
                    {r.email && <span className="small mute"> {r.email}</span>}
                  </td>
                  <td data-label={t('设备')}>{label(r)}{r.deviceId && <span className="small mute mono"> · ~{r.deviceId}</span>}{r.keySource === 'client' && <span className="tag" style={{ marginLeft: 6 }}>{t('自研客户端')}</span>}</td>
                  <td data-label={t('公钥指纹')} className="mono" title={r.fingerprint}>{r.fingerprint.slice(0, 16)}…</td>
                  <td data-label={t('隧道地址')} className="mono">{r.addresses.length === 0 ? '—' : r.addresses.map((a) => `${a.ip}（${a.inboundTag}）`).join('、')}</td>
                  <td data-label={t('状态')}>{r.status === 'active' ? <span className="tag">{statusLabel[r.status]}</span> : <span className="tag off">{statusLabel[r.status]}</span>}</td>
                  <td data-label={t('签发')} className="mono">{date(r.issuedAt)}</td>
                  <td data-label={t('可用入站')} className="mono">{r.inboundCount}</td>
                  <td className="rt-actions" style={{ textAlign: 'right' }}>
                    {r.status === 'active' && <>
                      {r.keySource !== 'client' && <>
                        <button className="link" type="button" disabled={busy} onClick={() => { setDlRow(r); setDlInbound(inbounds.data?.[0]?.id ?? ''); setDlMode('') }}>{t('下载 .conf')}</button>
                        <button className="link" type="button" style={{ marginLeft: 12 }} disabled={busy} onClick={() => { setLinkRow(r); setLinkInbound(inbounds.data?.[0]?.id ?? ''); setLinkURL('') }}>{t('生成一次性链接')}</button>
                        <button className="link" type="button" style={{ marginLeft: 12 }} disabled={busy} onClick={async () => {
                          if (await confirm(t('给 {name} 的设备「{device}」重签 WireGuard 密钥？旧密钥立即失效，用户需重新下载 .conf；钉住的隧道地址不变。', { name: r.username, device: label(r) })))
                            run(async () => { await post(`/users/${r.userId}/wg-key/reissue`, { deviceId: r.deviceId ?? '' }); afterMutation() }, t('密钥已重签'))
                        }}>{t('重签')}</button>
                      </>}
                      <button className="link" type="button" style={{ color: 'var(--bad)', marginLeft: 12 }} disabled={busy} onClick={async () => {
                        if (await confirm(t('吊销 {name} 的设备「{device}」的 WireGuard 密钥？该设备将立即无法连接，钉住的隧道地址会释放。', { name: r.username, device: label(r) }), { danger: true }))
                          run(async () => { await del(`/users/${r.userId}/wg-key`, { deviceId: r.deviceId ?? '' }); afterMutation() }, t('密钥已吊销'))
                      }}>{t('吊销')}</button>
                    </>}
                    {r.status !== 'active' && (
                      <button className="link" type="button" style={{ color: 'var(--bad)' }} disabled={busy} onClick={async () => {
                        if (await confirm(t('删除 {name} 的设备「{device}」的密钥记录？其设备令牌、直连 PSK 与残留的隧道地址会一并清除，不可恢复。', { name: r.username, device: label(r) }), { danger: true }))
                          run(async () => { await post(`/users/${r.userId}/wg-key/delete`, { deviceId: r.deviceId ?? '' }); afterMutation() }, t('密钥记录已删除'))
                      }}>{t('删除')}</button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        {total > pageSize && (
          <div className="row" style={{ padding: '10px 20px' }}>
            <span className="small mute">{t('第 {from}–{to} 个，共 {total} 个', { from: page * pageSize + 1, to: Math.min(total, (page + 1) * pageSize), total })}</span>
            <GlassButton size="sm" disabled={page === 0} onClick={() => setPage(page - 1)}>{t('上一页')}</GlassButton>
            <GlassButton size="sm" disabled={(page + 1) * pageSize >= total} onClick={() => setPage(page + 1)}>{t('下一页')}</GlassButton>
          </div>
        )}
      </section>

      {dlRow && (
        <Modal title={t('下载 .conf')} onClose={() => setDlRow(null)} footer={<>
          <GlassButton disabled={busy} onClick={() => setDlRow(null)}>{t('取消')}</GlassButton>
          <GlassButton material="tinted" disabled={busy || !dlInbound} onClick={doDownload}>{t('下载')}</GlassButton>
        </>}>
          <p className="small mute">{t('为 {name} 的设备「{device}」生成 WireGuard 客户端配置。配置文件含设备私钥，每次下载都会记审计。', { name: dlRow.username, device: label(dlRow) })}</p>
          <label className="small" style={{ display: 'block', marginTop: 10 }}>{t('入站')}
            <select className="input" style={{ marginTop: 4 }} value={dlInbound} onChange={(e) => setDlInbound(e.target.value)}>
              {(inbounds.data ?? []).map((i) => <option key={i.id} value={i.id}>{i.tag}（{nodeName(i.nodeId)}）</option>)}
            </select>
          </label>
          <label className="small" style={{ display: 'block', marginTop: 10 }}>{t('模式')}
            <select className="input" style={{ marginTop: 4 }} value={dlMode} onChange={(e) => setDlMode(e.target.value as typeof dlMode)}>
              <option value="">{t('入站默认')}</option>
              <option value="mesh">{t('组网（仅组网流量走隧道）')}</option>
              <option value="full">{t('全隧道（全部流量走隧道）')}</option>
            </select>
          </label>
        </Modal>
      )}

      {linkRow && (
        <Modal title={t('一次性下载链接')} onClose={() => setLinkRow(null)} footer={<>
          <GlassButton disabled={busy} onClick={() => setLinkRow(null)}>{t('关闭')}</GlassButton>
          {!linkURL && <GlassButton material="tinted" disabled={busy || !linkInbound} onClick={doLink}>{t('生成链接')}</GlassButton>}
          {linkURL && <GlassButton material="tinted" onClick={() => copyText(linkURL)}>{t('复制链接')}</GlassButton>}
        </>}>
          <p className="small mute">{t('为 {name} 的设备「{device}」生成一次性下载链接：5 分钟内有效、只能下载一次，设备重签后链接自动失效。链接即凭证，请通过安全渠道发给用户。', { name: linkRow.username, device: label(linkRow) })}</p>
          <label className="small" style={{ display: 'block', marginTop: 10 }}>{t('入站')}
            <select className="input" style={{ marginTop: 4 }} value={linkInbound} disabled={!!linkURL} onChange={(e) => setLinkInbound(e.target.value)}>
              {(inbounds.data ?? []).map((i) => <option key={i.id} value={i.id}>{i.tag}（{nodeName(i.nodeId)}）</option>)}
            </select>
          </label>
          {linkURL && <p className="mono small" style={{ marginTop: 10, wordBreak: 'break-all' }}>{linkURL}</p>}
        </Modal>
      )}
    </>
  )
}
