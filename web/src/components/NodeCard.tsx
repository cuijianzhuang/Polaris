import CountryFlag, { FlagText } from './CountryFlag'
import { useEffect, useState, type ReactNode } from 'react'
import { bps, bytes, coreLabel, coreShort, coreTagClass, nodeStatus, netUsed } from '../format'
import type { Node, NodeTraffic } from '../types'
import { t, tr } from '../i18n'

// Rate history per node, filled from heartbeats as they arrive (kept across
// page switches for the session).
const MAX = 40
const history = new Map<string, { at: string; rx: number; tx: number }[]>()
const subs = new Set<() => void>()

export function recordRates(nodes: Node[]) {
  let changed = false
  for (const n of nodes) {
    if (!n.connected || !n.lastSeen) continue
    const h = history.get(n.id) ?? []
    if (h.length && h[h.length - 1].at === n.lastSeen) continue
    h.push({ at: n.lastSeen, rx: n.system.rxBps, tx: n.system.txBps })
    if (h.length > MAX) h.shift()
    history.set(n.id, h)
    changed = true
  }
  if (changed) subs.forEach((f) => f())
}

function useHistory(id: string) {
  const [, tick] = useState(0)
  useEffect(() => { const f = () => tick((x) => x + 1); subs.add(f); return () => { subs.delete(f) } }, [])
  return history.get(id) ?? []
}

function Ring({ value, label }: { value: number; label: string }) {
  const v = Math.max(0, Math.min(100, value || 0))
  const r = 17, c = 2 * Math.PI * r
  const color = v >= 85 ? 'var(--bad)' : v >= 60 ? 'var(--warn)' : 'var(--pri)'
  return (
    <div className="gauge" title={`${label} ${v.toFixed(1)}%`}>
      <svg width="44" height="44" viewBox="0 0 44 44" aria-hidden="true">
        <circle cx="22" cy="22" r={r} fill="none" style={{ stroke: 'var(--line-2)' }} strokeWidth="4" />
        <circle cx="22" cy="22" r={r} fill="none" stroke={color} strokeWidth="4" strokeLinecap="round"
          strokeDasharray={`${(v / 100) * c} ${c}`} transform="rotate(-90 22 22)" style={{ transition: 'stroke-dasharray .6s var(--ease-out)' }} />
      </svg>
      <span className="gauge-v">{Math.round(v)}<small>%</small></span>
      <span className="gauge-l">{label}</span>
    </div>
  )
}

function Spark({ id }: { id: string }) {
  const h = useHistory(id)
  const W = 120, H = 36
  if (h.length < 2) return <div className="spark-empty">{t('收集速率中…')}</div>
  const max = Math.max(1, ...h.map((p) => p.rx + p.tx))
  const pts = h.map((p, i) => `${((i / (MAX - 1)) * W + (W - ((h.length - 1) / (MAX - 1)) * W)).toFixed(1)},${(H - 2 - ((p.rx + p.tx) / max) * (H - 6)).toFixed(1)}`)
  const first = pts[0].split(',')[0]
  return (
    <svg className="spark" width="100%" height={H} viewBox={`0 0 ${W} ${H}`} preserveAspectRatio="none" aria-hidden="true">
      <path d={`M${first},${H} L${pts.join(' L')} L${W},${H} Z`} style={{ fill: 'color-mix(in srgb, var(--pri) 14%, transparent)' }} />
      <path d={`M${pts.join(' L')}`} fill="none" style={{ stroke: 'var(--pri)' }} strokeWidth="1.6" vectorEffect="non-scaling-stroke" strokeLinejoin="round" />
    </svg>
  )
}

function useTick(on: boolean) {
  const [, tick] = useState(0)
  useEffect(() => {
    if (!on) return
    const t = setInterval(() => tick((x) => x + 1), 1000)
    return () => clearInterval(t)
  }, [on])
}

function dur(sec: number) {
  sec = Math.max(0, Math.round(sec))
  return sec < 60 ? t('{s} 秒', { s: sec }) : t('{m} 分 {s} 秒', { m: Math.floor(sec / 60), s: sec % 60 })
}

// NodeActivity shows what the agent is doing: the current step with a
// progress bar (bytes when known), how a recent activity ended, or that the
// panel is still waiting for the node to pick up a new revision.
export function NodeActivity({ n, compact }: { n: Node; compact?: boolean }) {
  const p = n.progress
  const waiting = !p?.active && n.connected && n.appliedRev < n.desiredRev && n.status !== 'error'
  useTick(!!p?.active || waiting)
  if (p?.active) {
    const pct = p.total > 0 ? Math.min(100, (p.done / p.total) * 100) : -1
    const elapsed = Date.now() / 1000 - p.startedAt
    return (
      <div className={'nact' + (compact ? ' compact' : '')} role="status" aria-live="polite">
        <div className="nact-row">
          <span className="nact-stage"><span className="spinner" /><span className="nact-text">{p.stage ? tr(p.stage) : t('处理中')}</span>{p.rev && !compact ? <span className="nact-dim">· rev {p.rev}</span> : null}</span>
          <span className="nact-dim mono">{pct >= 0 ? `${bytes(p.done)} / ${bytes(p.total)} · ${Math.round(pct)}%` : p.done > 0 ? bytes(p.done) : ''}{!compact && ' · ' + t('已用 {d}', { d: dur(elapsed) })}</span>
        </div>
        <div className={'nact-bar' + (pct < 0 ? ' indet' : '')}><span style={pct >= 0 ? { width: pct + '%' } : undefined} /></div>
      </div>
    )
  }
  if (p && !p.active) {
    const took = (new Date(p.at).getTime() / 1000) - p.startedAt
    return p.error
      ? <div className={'nact bad' + (compact ? ' compact' : '')} role="status"><span className="nact-stage"><span className="nact-text">✗ {p.stage ? t('{stage} 失败', { stage: tr(p.stage) }) : t('失败')}</span></span>{!compact && <span className="nact-err">{p.error}</span>}</div>
      : <div className={'nact ok' + (compact ? ' compact' : '')} role="status"><span className="nact-stage">✓ {p.rev ? t('rev {rev} 已应用', { rev: p.rev }) : t('已完成')}</span><span className="nact-dim">{t('用时 {d}', { d: dur(took) })}</span></div>
  }
  if (waiting) {
    return (
      <div className={'nact' + (compact ? ' compact' : '')} role="status">
        <div className="nact-row"><span className="nact-stage"><span className="spinner" />{t('等待节点应用 rev {rev}', { rev: n.desiredRev })}</span><span className="nact-dim mono">{t('当前 rev {rev}', { rev: n.appliedRev })}</span></div>
        <div className="nact-bar indet"><span /></div>
      </div>
    )
  }
  return null
}

// NetUsage shows the server's traffic this billing cycle against its allowance.
export function NetUsage({ n }: { n: Node }) {
  const used = netUsed(n)
  const limit = n.netLimit ?? 0
  if (!limit && !used) return null
  const pct = limit ? Math.min(100, (100 * used) / limit) : 0
  const warn = n.netWarnPct || 80
  const cls = pct >= 100 ? 'bad' : pct >= warn ? 'warn' : ''
  return (
    <div className="nc-net" title={t('本周期 ↓ {rx} · ↑ {tx}', { rx: bytes(n.netRx), tx: bytes(n.netTx) }) + (n.netResetDay ? t(' · 每月 {d} 日重置', { d: n.netResetDay }) : '')}>
      <div className="nc-net-row"><span>{t('服务器流量')}</span><span className="mono">{bytes(used)}{limit ? ` / ${bytes(limit)}` : ''}</span></div>
      {limit > 0 && <div className={'nc-net-bar ' + cls}><span style={{ width: pct + '%' }} /></div>}
    </div>
  )
}

// User-brought nodes carry an internal name (un-<id>) nobody should see;
// the admin UI shows the owner's display name instead.
export function nodeDisplayName(n: Node) { return n.ownerId ? (n.displayName || n.name) : n.name }

// NodeReviewBadge marks a user-brought node waiting for (or refused) the
// admin's review; approved and admin nodes get no badge.
export function NodeReviewBadge({ n }: { n: Node }) {
  if (!n.ownerId) return null
  if (n.reviewState === 'pending') return <span className="tag warn" style={{ marginLeft: 6 }}>{t('待审批')}</span>
  if (n.reviewState === 'rejected') return <span className="tag" style={{ marginLeft: 6, color: 'var(--bad)' }}>{t('已拒绝')}</span>
  return null
}

// NodeCard is one tile of the node wall: status, live rate with a sparkline,
// CPU and memory rings, today's traffic and cores.
export default function NodeCard({ n, on, onClick, traffic, badge, ownerKind }: { n: Node; on: boolean; onClick: () => void; traffic?: NodeTraffic; badge?: ReactNode; ownerKind?: boolean }) {
  const st = nodeStatus[n.status] ?? nodeStatus.pending
  const addr = n.domain || n.address || n.publicIpv4 || n.publicIpv6 // same order as the subscription
  return (
    <button type="button" className={'ncard' + (on ? ' on' : '') + (n.connected ? '' : ' down')} aria-pressed={on} onClick={onClick}>
      <div className="nc-head">
        <span className="nc-name"><span className={'dot' + (n.status === 'online' ? ' live' : '')} style={{ background: st.color, color: st.color }} /><CountryFlag code={n.flag} /> <FlagText>{nodeDisplayName(n)}</FlagText>{(n.level ?? 0) > 0 && <span className="tag info-tag" style={{ marginLeft: 6 }}>Lv.{n.level}</span>}<NodeReviewBadge n={n} /></span>
        <span className={'st ' + st.cls}>{st.label}</span>
      </div>
      <div className="nc-sub">{[n.region, addr].filter(Boolean).join(' · ') || <span style={{ color: 'var(--warn-ink)' }}>{t('无公网地址')}</span>}{n.ownerId && <span className="tag" style={{ marginLeft: 6 }} title={t('归属用户')}>{ownerKind ? `${t('用户托管')} · ${n.ownerName || n.ownerId}` : (n.ownerName || n.ownerId)}</span>}{badge}</div>
      {n.connected ? (
        <div className="nc-body">
          <div className="nc-rate">
            <div className="nc-rate-v"><span>↓ {bps(n.system.rxBps)}</span><span>↑ {bps(n.system.txBps)}</span></div>
            <Spark id={n.id} />
          </div>
          <Ring value={n.system.cpu} label="CPU" />
          <Ring value={n.system.mem} label={t('内存')} />
        </div>
      ) : <div className="nc-off">{n.status === 'pending' ? t('等待 Agent 接入') : t('节点离线，暂无实时数据')}</div>}
      <NodeActivity n={n} compact />
      <NetUsage n={n} />
      <div className="nc-foot">
        <span className="nc-today mono">{traffic ? t('今日 {n}', { n: bytes(traffic.todayUp + traffic.todayDown) }) : t('今日 —')}</span>
        <span className="nc-cores" title={n.cores.map((c) => coreLabel[c.type]).join(' · ')}>{n.cores.slice(0, 4).map((c) => <span key={c.id} className={coreTagClass(c.type)}>{coreShort[c.type]}</span>)}{n.cores.length > 4 && <span className="tag">+{n.cores.length - 4}</span>}</span>
      </div>
    </button>
  )
}
