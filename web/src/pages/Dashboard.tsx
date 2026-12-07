import OperationalOverview, { type OperationalData } from '../components/OperationalOverview'
import { useState } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { get } from '../api'
import { useNodes } from '../App'
import { RefreshPicker, useLoad, usePoll, useRefresh, useWidth } from '../components/ui'
import { GlassButton, GlassLayerMount, GlassTabs, glassHostProps } from '../components/glass'
import TagTraffic from '../components/TagTraffic'
import { Icon } from '../components/Icons'
import { bps, bytes, coreLabel, coreShort, coreTagClass, nodeStatus, ago } from '../format'
import type { Node, NodeTraffic } from '../types'
import { t } from '../i18n'

interface Overview {
  operational?: OperationalData
  nodes: { online: number; total: number; timeout: number; error?: number }
  users: { online: number; active: number; total: number }
  usage?: { instancesOnline?: number; panelsOnline?: number; instances30d: number; instances7d: number; pro30d: number; community30d: number; versions30d?: { version: string; count: number }[] }
  today: { Up: number; Down: number }
  month: { Up: number; Down: number }
  rate: { rxBps: number; txBps: number; peakNode: string }
  trend: { date: string; up: number; down: number }[]
  topUsers: { userId: string; username: string; up: number; down: number }[]
  attention: { warnDays: number; expiring: number; limited: number; expired: number; near: number }
  cores: Record<string, number>
}

const weekday = [t('周日'), t('周一'), t('周二'), t('周三'), t('周四'), t('周五'), t('周六')]

function Trend({ data }: { data: Overview['trend'] }) {
  const [ref, W] = useWidth<HTMLDivElement>()
  const [hover, setHover] = useState<number | null>(null)
  const H = 220, L = 56, R = Math.max(L + 10, W - 12), T = 14, B = 190
  const max = Math.max(1, ...data.map((d) => Math.max(d.up, d.down)))
  const x = (i: number) => L + (i * (R - L)) / Math.max(1, data.length - 1)
  const y = (v: number) => B - (v / max) * (B - T)
  const pts = (k: 'up' | 'down') => data.map((d, i) => `${x(i).toFixed(1)} ${y(d[k]).toFixed(1)}`)
  const line = (k: 'up' | 'down') => 'M' + pts(k).join(' L')
  const area = (k: 'up' | 'down') => `${line(k)} L${x(data.length - 1).toFixed(1)} ${B} L${L} ${B} Z`
  const every = Math.max(1, Math.ceil(data.length / Math.max(2, Math.floor((R - L) / 56))))
  const label = (d: string) => data.length <= 7 ? weekday[new Date(d + 'T00:00:00').getDay()] : d.slice(5)
  const onMove = (e: React.PointerEvent<SVGRectElement>) => {
    const box = e.currentTarget.getBoundingClientRect()
    const i = Math.round(((e.clientX - box.left) / box.width) * (data.length - 1))
    setHover(Math.min(data.length - 1, Math.max(0, i)))
  }
  const h = hover !== null ? data[hover] : null
  return (
    <div ref={ref} className="trend-wrap">
      {W > 0 && (
        <svg className="trend" width={W} height={H} role="img" aria-label={t('近 {n} 天流量趋势', { n: data.length })}>
          <defs>
            <linearGradient id="tr-down" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stopColor="var(--pri)" stopOpacity=".22" /><stop offset="1" stopColor="var(--pri)" stopOpacity="0" /></linearGradient>
          </defs>
          <g style={{ stroke: 'var(--line-2)' }}>{[0, 0.5, 1].map((f) => <line key={f} x1={L} x2={R} y1={B - f * (B - T)} y2={B - f * (B - T)} style={f === 0 ? { stroke: 'var(--input)' } : undefined} />)}</g>
          <g style={{ fill: 'var(--mute)' }} fontSize="11" fontFamily="IBM Plex Mono">
            {[0, 0.5, 1].map((f) => <text key={f} x={L - 8} y={B - f * (B - T) + 4} textAnchor="end">{f ? bytes(max * f) : '0'}</text>)}
            {data.map((d, i) => (data.length - 1 - i) % every === 0 &&
              <text key={d.date} x={x(i)} y={210} textAnchor="middle">{i === data.length - 1 ? t('今天') : label(d.date)}</text>)}
          </g>
          <path d={area('down')} fill="url(#tr-down)" />
          <path d={line('down')} fill="none" style={{ stroke: 'var(--pri)' }} strokeWidth="2.5" strokeLinejoin="round" />
          <path d={line('up')} fill="none" style={{ stroke: 'var(--chart-up, var(--warn))' }} strokeWidth="2" strokeDasharray="5 4" strokeLinejoin="round" />
          {h && hover !== null && <g>
            <line x1={x(hover)} x2={x(hover)} y1={T} y2={B} style={{ stroke: 'var(--input)' }} strokeDasharray="3 3" />
            <circle cx={x(hover)} cy={y(h.down)} r="4" style={{ fill: 'var(--card)', stroke: 'var(--pri)' }} strokeWidth="2" />
            <circle cx={x(hover)} cy={y(h.up)} r="3.5" style={{ fill: 'var(--card)', stroke: 'var(--chart-up, var(--warn))' }} strokeWidth="2" />
          </g>}
          <rect x={L} y={T} width={R - L} height={B - T} fill="transparent" onPointerMove={onMove} onPointerLeave={() => setHover(null)} />
        </svg>
      )}
      {h && hover !== null && (
        <div className="tip" style={{ left: Math.min(Math.max(x(hover), 70), W - 70), top: 4 }}>
          <div className="tip-t">{h.date} {weekday[new Date(h.date + 'T00:00:00').getDay()]}</div>
          <div><i style={{ background: 'var(--pri)' }} />{t('下行')} <b>{bytes(h.down)}</b></div>
          <div><i style={{ background: 'var(--chart-up, var(--warn))' }} />{t('上行')} <b>{bytes(h.up)}</b></div>
        </div>
      )}
    </div>
  )
}

function TopUsers({ list }: { list: Overview['topUsers'] }) {
  const max = Math.max(1, ...list.map((u) => u.up + u.down))
  if (!list.length) return <div className="empty" style={{ padding: '32px 0' }}>{t('今天还没有用户流量')}</div>
  return (
    <ol className="toplist">
      {list.map((u, i) => (
        <li key={u.userId}>
          <span className={'rank r' + (i + 1)}>{i + 1}</span>
          <div style={{ flex: 1, minWidth: 0 }}>
            <div className="row" style={{ justifyContent: 'space-between', gap: 8 }}>
              <Link to={'/users?q=' + encodeURIComponent(u.username || u.userId)} className="ellipsis">{u.username || u.userId}</Link>
              <span className="mono">{bytes(u.up + u.down)}</span>
            </div>
            <div className="bar" style={{ marginTop: 6 }}><div style={{ width: `${((u.up + u.down) / max) * 100}%` }} /></div>
          </div>
        </li>
      ))}
    </ol>
  )
}

function Attention({ d }: { d: Overview }) {
  const a = d.attention
  const items: { n: number; text: string; to: string; cls: string }[] = [
    { n: d.nodes.timeout, text: t('个节点离线'), to: '/nodes', cls: 'bad' },
    { n: d.nodes.error ?? 0, text: t('个节点下发失败'), to: '/nodes', cls: 'bad' },
    { n: a.limited, text: t('个用户已超额'), to: '/users?filter=limited', cls: 'bad' },
    { n: a.expired, text: t('个用户已过期'), to: '/users?filter=expired', cls: 'warn' },
    { n: a.expiring, text: t('个用户 {days} 天内到期', { days: a.warnDays }), to: '/users?filter=expiring', cls: 'warn' },
    { n: a.near, text: t('个用户流量用了 80% 以上'), to: '/users?filter=near', cls: 'warn' },
  ].filter((x) => x.n > 0)
  return (
    <div className="attn" aria-label={t('需要关注')}>
      {items.length === 0
        ? <span className="attn-item ok">✓ {t('节点在线，用户额度与有效期正常')}</span>
        : items.map((x) => <Link key={x.text} to={x.to} className={'attn-item ' + x.cls}><b>{x.n}</b>{x.text} ›</Link>)}
    </div>
  )
}

export function NodeRow({ n, t: tt, onClick }: { n: Node; t?: NodeTraffic; onClick?: () => void }) {
  const st = nodeStatus[n.status] ?? nodeStatus.pending
  const syncing = n.appliedRev < n.desiredRev
  return (
    <tr className={onClick ? 'clickable' : ''} onClick={onClick}>
      <td className="rt-head" style={{ fontWeight: 500 }}>{n.name}</td>
      <td data-label={t('地区')}>{n.region || '—'}</td>
      <td data-label={t('内核')}>{n.cores.length ? n.cores.map((c) => <span key={c.id} className={coreTagClass(c.type)}>{coreShort[c.type]}</span>) : '—'}</td>
      <td data-label={t('CPU / 内存')} className="mono">{n.connected ? `${n.system.cpu}% / ${n.system.mem}%` : '—'}</td>
      <td data-label={t('实时速率')} className="mono">{n.connected ? `↓ ${bps(n.system.rxBps)} ↑ ${bps(n.system.txBps)}` : '—'}</td>
      <td data-label={t('今日流量')} className="mono">{tt ? `↑ ${bytes(tt.todayUp)} ↓ ${bytes(tt.todayDown)}` : '—'}</td>
      <td data-label={t('配置版本')} className="mono" style={syncing ? { color: 'var(--warn)' } : undefined}>
        {syncing ? `rev ${n.appliedRev} → ${n.desiredRev}` : `rev ${n.appliedRev}${n.appliedRev ? ' ✓' : ''}`}
      </td>
      <td data-label={t('状态')}><span><span className="dot" style={{ background: st.color }} />{st.label}{n.status === 'offline' && n.lastSeen ? ` · ${ago(n.lastSeen)}` : ''}</span></td>
    </tr>
  )
}

interface AggregateRow {
  name: string; users: number; onlineUsers: number; nodes: number; nodesOnline: number
  trafficUp: number; trafficDown: number; stale: boolean; failed: boolean; ageSeconds: number
}
interface Aggregate {
  totalUsers: number; totalOnline: number; totalNodes: number; totalNodesOnline: number
  totalTrafficUp: number; totalTrafficDown: number; panels: AggregateRow[]
}

function PanelsCard() {
  const agg = useLoad((signal) => get<Aggregate>('/panels/aggregate', signal))
  const d = agg.error ? undefined : agg.data
  if (!d) return null
  const unhealthy = d.panels.filter((r) => r.failed || r.stale).length
  return (
    <section className="card">
      <div className="ctitle">
        <span>{t('全部面板')}</span>
        <Link to="/panels" style={{ fontSize: 13, fontWeight: 500 }}>{t('多机管理')}</Link>
      </div>
      {d.panels.length === 0 ? (
        <div className="empty">{t('还没有注册任何面板')} <Link to="/panels">{t('去多机页注册')}</Link></div>
      ) : (
        <>
          <div className="row" style={{ gap: 28, flexWrap: 'wrap', marginTop: 4 }}>
            <div><div className="label">{t('在线用户')}</div><div className="val" style={{ fontSize: 20 }}>{d.totalOnline}<span className="of"> / {d.totalUsers}</span></div></div>
            <div><div className="label">{t('在线节点')}</div><div className="val" style={{ fontSize: 20 }}>{d.totalNodesOnline}<span className="of"> / {d.totalNodes}</span></div></div>
            <div><div className="label">{t('本月流量')}</div><div className="val" style={{ fontSize: 20 }}>{bytes(d.totalTrafficUp + d.totalTrafficDown)}</div></div>
            {unhealthy > 0 && <div><div className="label">{t('健康')}</div><div className="val" style={{ fontSize: 20, color: 'var(--warn)' }}>{t('{n} 台异常', { n: unhealthy })}</div></div>}
          </div>
          <div className="scroll" style={{ marginTop: 8 }}>
            <table className="rtable">
              <thead><tr><th>{t('名称')}</th><th>{t('用户')}</th><th>{t('节点')}</th><th>{t('本月流量')}</th><th>{t('快照年龄')}</th><th>{t('健康')}</th></tr></thead>
              <tbody>
                {d.panels.map((r) => (
                  <tr key={r.name}>
                    <td style={{ fontWeight: 500 }}>{r.name}</td>
                    <td><div className="mono">{r.failed ? '—' : r.users}</div><div className="small mute">{r.failed ? '' : t('在线 {n}', { n: r.onlineUsers })}</div></td>
                    <td><div className="mono">{r.failed ? '—' : r.nodes}</div><div className="small mute">{r.failed ? '' : t('在线 {n}', { n: r.nodesOnline })}</div></td>
                    <td className="mono">{r.failed ? '—' : bytes(r.trafficUp + r.trafficDown)}</td>
                    <td>{r.failed ? '—' : r.ageSeconds > 0 ? ago(new Date(Date.now() - r.ageSeconds * 1000).toISOString()) : t('刚刚')}</td>
                    <td>{r.failed ? <span className="tag bad">{t('失败')}</span> : r.stale ? <span className="tag warn">{t('陈旧')}</span> : <span className="tag ok">{t('健康正常')}</span>}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}
    </section>
  )
}

export default function Dashboard() {
  const { nodes } = useNodes()
  const nav = useNavigate()
  const [days, setDays] = useState(7)
  const overview = useLoad((signal) => get<Overview>('/stats/overview?days=' + days, signal), [nodes.length, days])
  const data = overview.data
  const traffic = useLoad((signal) => get<Record<string, NodeTraffic>>('/stats/nodes', signal).catch(() => ({} as Record<string, NodeTraffic>)), [nodes.length])
  const [refreshMs, setRefreshMs] = useRefresh(10000)
  const reloadAll = () => { overview.reload(); traffic.reload() }
  usePoll(reloadAll, refreshMs)
  const live = nodes.filter((n) => n.connected)
  const rx = live.reduce((s, n) => s + n.system.rxBps, 0), tx = live.reduce((s, n) => s + n.system.txBps, 0)
  const cores = Object.entries(data?.cores ?? {}).filter(([, n]) => n > 0)
  return (
    <>
      <div className="top">
        <div><h1>{t('仪表盘')}</h1><div className="sub">{t('查看节点、流量与运维状态')}</div></div>
        <div className="row">
          <RefreshPicker ms={refreshMs} onChange={setRefreshMs} onNow={reloadAll} />
          <GlassButton size="md" onClick={() => nav('/nodes?new=1')}>{t('添加节点')}</GlassButton>
          <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} onClick={() => nav('/users?new=1')}>{t('新建用户')}</GlassButton>
        </div>
      </div>
      <section className="grid dashboard-metrics" aria-label={t('概览')}>
        <Link to="/nodes" className="card kpi" {...glassHostProps()}><GlassLayerMount /><span className="kpi-ico ok"><Icon.Server /></span><div className="label">{t('在线节点')}</div><div className="val">{data?.nodes.online ?? '—'}<span className="of"> / {data?.nodes.total ?? '—'}</span></div><div className="foot">{data?.nodes.timeout ? t('{n} 个离线', { n: data.nodes.timeout }) : t('全部在线')}{data?.nodes.error ? ' · ' + t('{n} 个下发失败', { n: data.nodes.error }) : ''}</div></Link>
        <Link to="/users?filter=online" className="card kpi" {...glassHostProps()}><GlassLayerMount /><span className="kpi-ico"><Icon.Users /></span><div className="label">{t('在线用户')}</div><div className="val">{data?.users.online ?? '—'}</div><div className="foot">{t('有效 {active} · 共 {total} 个用户', { active: data?.users.active ?? 0, total: data?.users.total ?? 0 })}</div></Link>
        {data?.usage && <div className="card kpi" {...glassHostProps()}><GlassLayerMount /><span className="kpi-ico violet"><Icon.Globe /></span><div className="label">{data.usage.instancesOnline != null ? t('在线实例') : t('在用实例')}</div><div className="val">{data.usage.instancesOnline ?? data.usage.instances30d}</div><div className="foot">{data.usage.panelsOnline != null ? t('在线面板 {panels} 台 · 30 天内活跃 {total} · Pro {pro} · 社区版 {community}', { panels: data.usage.panelsOnline, total: data.usage.instances30d, pro: data.usage.pro30d, community: data.usage.community30d }) : t('30 天内活跃 {total} · Pro {pro} · 社区版 {community}', { total: data.usage.instances30d, pro: data.usage.pro30d, community: data.usage.community30d })}</div>{!!data.usage.versions30d?.length && <div className="foot mono">{(data.usage.versions30d ?? []).slice(0, 3).map((v) => `${v.version || '?'} · ${v.count}`).join('  ')}{(data.usage.versions30d?.length ?? 0) > 3 ? `  +${(data.usage.versions30d?.length ?? 0) - 3}` : ''}</div>}</div>}
        <div className="card kpi" {...glassHostProps()}><GlassLayerMount /><span className="kpi-ico violet"><Icon.Download /></span><div className="label">{t('今日流量')}</div><div className="val">{bytes((data?.today.Up ?? 0) + (data?.today.Down ?? 0))}</div><div className="foot">↑ {bytes(data?.today.Up)} · ↓ {bytes(data?.today.Down)} · {t('本月 {v}', { v: bytes((data?.month.Up ?? 0) + (data?.month.Down ?? 0)) })}</div></div>
        <div className="card kpi" {...glassHostProps()}><GlassLayerMount /><span className="kpi-ico warn"><Icon.Cpu /></span><div className="label">{t('实时速率')}</div><div className="val">{bps(rx + tx)}</div><div className="foot">↓ {bps(rx)} · ↑ {bps(tx)}{data?.rate.peakNode ? ' · ' + t('峰值 {node}', { node: data.rate.peakNode }) : ''}</div></div>
      </section>
      {data && <Attention d={data} />}
      {data && <OperationalOverview data={data.operational} />}
      <section className="grid g3 dashboard-insights">
        <div {...glassHostProps()} className="card" style={{ gridColumn: 'span 2', minWidth: 0 }}>
          <GlassLayerMount />
          <div className="ctitle">
            <span>{t('流量趋势')}</span>
            <span className="row" style={{ gap: 12 }}>
              <span className="sub legend" style={{ margin: 0 }}><i style={{ background: 'var(--pri)' }} />{t('下行')}<i className="dash" style={{ borderColor: 'var(--chart-up, var(--warn))' }} />{t('上行')}</span>
              <GlassTabs size="sm" aria-label={t('趋势天数')} options={[7, 30].map((d) => ({ value: String(d), label: t('{n} 天', { n: d }) }))} value={String(days)} onValueChange={(v) => setDays(Number(v))} />
            </span>
          </div>
          {data && <Trend data={data.trend} />}
        </div>
        <div {...glassHostProps()} className="card">
          <GlassLayerMount />
          <div className="ctitle"><span>{t('今日用户排行')}</span><Link to="/users" style={{ fontSize: 13, fontWeight: 500 }}>{t('全部用户')}</Link></div>
          {data && <TopUsers list={data.topUsers} />}
        </div>
      </section>
      <section className="card">
        <div className="ctitle">
          <span>{t('节点状态')}</span>
          <span className="row" style={{ gap: 6 }}>
            {cores.map(([c, n]) => <span key={c} className={coreTagClass(c)} title={coreLabel[c]}>{coreShort[c as keyof typeof coreShort] ?? c} × {n}</span>)}
            <Link to="/nodes" style={{ fontSize: 13, fontWeight: 500, marginLeft: 6 }}>{t('全部节点')}</Link>
          </span>
        </div>
        <div className="scroll" style={{ marginTop: 8 }}>
          {nodes.length === 0 ? <div className="empty">{t('还没有节点，')}<Link to="/nodes?new=1">{t('添加第一个节点')}</Link></div> : (
            <table className="rtable">
              <thead><tr><th>{t('节点')}</th><th>{t('地区')}</th><th>{t('内核')}</th><th>{t('CPU / 内存')}</th><th>{t('实时速率')}</th><th>{t('今日流量')}</th><th>{t('配置版本')}</th><th>{t('状态')}</th></tr></thead>
              <tbody>{nodes.map((n) => <NodeRow key={n.id} n={n} t={traffic.data?.[n.id]} onClick={() => nav('/nodes?id=' + n.id)} />)}</tbody>
            </table>
          )}
        </div>
      </section>
      <PanelsCard />
      <TagTraffic />
    </>
  )
}
