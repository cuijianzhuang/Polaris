import CountryFlag, { FlagText } from './CountryFlag'
import { memo, useEffect, useState } from 'react'
import { bytes, bps, datetime, uptime } from '../format'
import { t } from '../i18n'
import { attention, dateMs, daysLeft, freshLatency, freshTelemetry, nodeTargets, percent, usedBytes } from '../probeMonitor'
import type { ProbeNode, ProbeTarget, ProbeView } from '../probeMonitor'
import '../../../internal/panel/probe_assets/monitor.css'

// Data-series colours: one low-saturation, theme-independent set shared
// with the public status page. Telecom / download = soft blue, Unicom /
// upload = soft indigo, Mobile = soft green-grey, anything else = grey.
export const carrierColor: Record<string, string> = { ct: '#7aa7d9', cu: '#a5a3e8', cm: '#7fb3a6' }
export const colorOf = (c: string) => carrierColor[c] ?? '#aeaeb2'
// Usage bars/rings: below 60% is normal load, shown in the system-blue
// accent — green/orange/red are reserved for status and thresholds
// (60-85% orange, >=85% red).
export const usageColor = (p: number) => p >= 85 ? 'var(--pv-red)' : p >= 60 ? 'var(--pv-yellow)' : 'var(--pv-accent)'
export const finiteNum = (v: unknown): v is number => typeof v === 'number' && Number.isFinite(v)
export const loadText = (n: ProbeNode) => finiteNum(n.load5) && finiteNum(n.load15) ? `${n.load1.toFixed(2)} / ${n.load5.toFixed(2)} / ${n.load15.toFixed(2)}` : finiteNum(n.load1) ? n.load1.toFixed(2) : '—'
export const hasSwap = (n: ProbeNode) => finiteNum(n.swapTotal) && n.swapTotal > 0 && finiteNum(n.swap)
// Network quality uses a severity scale, rather than carrier/accent colours:
// green = healthy, orange = notice/degraded, red = poor/failed. The accent
// stays an interface colour and never makes elevated latency look OK.
export const lossColor = (v: number) => v > 3 ? 'var(--pv-red)' : v > 1 ? 'var(--pv-orange)' : v > 0.2 ? 'var(--pv-yellow)' : 'var(--pv-green)'
export const pingColor = (ms: number | null | undefined) => ms == null ? 'var(--pv-mute)' : ms <= 0 ? 'var(--pv-red)' : ms <= 50 ? 'var(--pv-green)' : ms <= 120 ? 'var(--pv-yellow)' : ms <= 200 ? 'var(--pv-orange)' : 'var(--pv-red)'

// Advance from the server snapshot using elapsed browser time. A bad browser
// wall clock cannot make freshly reported telemetry appear years out of date.
export function useProbeClock(at?: string) {
  const [base, setBase] = useState({ server: Date.now(), received: performance.now() })
  const [now, setNow] = useState(performance.now())
  useEffect(() => { const received = performance.now(); setBase({ server: Number.isFinite(dateMs(at)) ? dateMs(at) : Date.now(), received }); setNow(received) }, [at])
  // Ticking every 5s re-renders every card even while nothing visible changes.
  // Keep the clock coarse (a minute) so the only thing a tick can flip is the
  // fresh/stale boundary, and skip the update when that boundary is far away.
  useEffect(() => {
    const id = setInterval(() => setNow(performance.now()), 60000)
    return () => clearInterval(id)
  }, [])
  return base.server + Math.max(0, now - base.received)
}

export function probeState(n: ProbeNode, now: number) {
  return !n.online ? 'off' : !freshTelemetry(n, now) ? 'stale' : n.status === 'error' ? 'error' : 'on'
}

export function ProbeBadge({ n, now }: { n: ProbeNode; now: number }) {
  const state = probeState(n, now)
  return <span className={'pv-st ' + state}><i />{state === 'off' ? t('离线') : state === 'stale' ? t('数据滞后') : state === 'error' ? t('配置异常') : t('在线')}</span>
}

export function NodeBadges({ n, now = Date.now() }: { n: ProbeNode; now?: number }) {
  const d = daysLeft(n.expireAt, now)
  const size = [n.cores ? n.cores + 'C' : '', n.memTotal ? bytes(n.memTotal).replace(' ', '') : '', n.diskTotal ? bytes(n.diskTotal).replace(' ', '') : ''].filter(Boolean).join(' / ')
  return <div className="pv-meta">
    {n.os && <span className="pv-badge pv-os" title={n.os}>{n.os}</span>}
    {size && <span className="pv-badge">{size}</span>}
    {(n.ipv4 || n.ipv6) && <span className="pv-badge v4">{n.ipv4 && n.ipv6 ? 'IPv4/6' : n.ipv4 ? 'IPv4' : 'IPv6'}</span>}
    {n.price && <span className="pv-badge cost">{n.price}</span>}
    {d != null && <span className={'pv-badge exp' + (d < 0 ? ' late' : d <= 7 ? ' near' : '')}>{d >= 0 ? t('剩 {n} 天', { n: d }) : t('已过期')}</span>}
  </div>
}

function Meter({ label, value }: { label: string; value: number | null }) {
  return <div className="pv-row"><span className="pv-k">{label}</span><span className="pv-track"><i style={{ width: (value == null ? 0 : percent(value)) + '%', background: usageColor(value ?? 0) }} /></span><span className="pv-val">{value == null ? '—' : value.toFixed(1) + '%'}</span></div>
}
function Ring({ label, value }: { label: string; value: number | null }) {
  const circumference = 2 * Math.PI * 31
  return <div className="pv-ring"><svg viewBox="0 0 80 80" role="img" aria-label={label + ' ' + (value == null ? t('等待上报') : value.toFixed(1) + '%')}><circle cx="40" cy="40" r="31" className="pv-ring-track" /><circle cx="40" cy="40" r="31" className="pv-ring-fill" style={{ stroke: value == null ? 'transparent' : usageColor(value), strokeDasharray: circumference, strokeDashoffset: circumference * (1 - percent(value ?? 0) / 100) }} /><text x="40" y="43" textAnchor="middle">{value == null ? '—' : value.toFixed(0) + '%'}</text></svg><span>{label}</span></div>
}

// Mini CPU trend from resSpark (last ~2h, 5-minute slots). Nulls break the
// line instead of being joined across gaps; too little data renders nothing.
export function ResSpark({ values }: { values?: (number | null)[] }) {
  const vs = values ?? []
  const present = vs.filter((v): v is number => finiteNum(v))
  if (present.length < 2) return null
  const W = 100, H = 24
  const x = (i: number) => vs.length <= 1 ? 0 : (i * W) / (vs.length - 1)
  const y = (v: number) => H - 2 - (percent(v) / 100) * (H - 4)
  const runs: number[][] = []
  let cur: number[] = []
  vs.forEach((v, i) => { if (finiteNum(v)) cur.push(i); else { if (cur.length) runs.push(cur); cur = [] } })
  if (cur.length) runs.push(cur)
  return <div className="pv-spark-row"><span>CPU · 2h</span><svg className="pv-spark" viewBox={`0 0 ${W} ${H}`} preserveAspectRatio="none" aria-hidden="true">{runs.map((run, k) => run.length === 1 ? <circle key={k} cx={x(run[0])} cy={y(vs[run[0]] as number)} r={1.4} fill="var(--pv-accent)" /> : <polyline key={k} fill="none" stroke="var(--pv-accent)" strokeWidth={1.4} strokeLinejoin="round" vectorEffect="non-scaling-stroke" points={run.map((i) => `${x(i)},${y(vs[i] as number)}`).join(' ')} />)}</svg></div>
}

const noSamples: (number | null)[] = Array(25).fill(null)
const bucketTime = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit' })
// Flat history strip: one equal-height cell per 5-minute slot, coloured by
// the slot's value on the severity scale (latency by pingColor, failure rate
// by lossColor). Hatched = no sample in the slot; a latency cell whose slot
// failed every probe is solid red. Same data as the old height bars, only
// the shape follows the reference card.
const Cells = memo(function Cells({ values, losses, start, loss = false }: { values: (number | null)[]; losses?: (number | null)[]; start?: string; loss?: boolean }) {
  const startAt = dateMs(start)
  return <span className="pvk-cells">
    {values.map((v, i) => {
      const failed = !loss && v == null && losses?.[i] === 100
      const when = Number.isFinite(startAt) ? bucketTime.format(startAt + i * 300000) + ' · ' : ''
      const tip = when + (failed ? t('本时段全部探测失败') : v == null ? t('本时段无样本') : loss ? t('探测失败率 {n}%', { n: v.toFixed(1) }) : t('平均 {n} ms', { n: v.toFixed(1) }))
      return <span key={i} className={failed ? 'failed' : v == null ? 'missing' : ''} title={tip}><i style={{ background: v == null ? undefined : loss ? lossColor(v) : pingColor(v) }} /></span>
    })}
  </span>
})

export function LatencyRows({ n, targets, now = Date.now() }: { n: ProbeNode; targets: ProbeTarget[]; now?: number }) {
  const ts = nodeTargets(n, targets)
  if (!ts.length) return <div className="pvk-lat-empty">{t('此节点未启用延迟探测')}</div>
  return <div className="pvk-lat">
    {ts.slice(0, 3).map((tg) => {
      const l = n.latency[tg.id], live = n.online && freshLatency(l, now)
      return <div className="pvk-q" key={tg.id}>
        <div className="pvk-qc">
          <div className="pvk-qh"><span className="pv-ln" title={tg.name}><i style={{ background: colorOf(tg.carrier) }} />{tg.name}</span><b style={{ color: live ? pingColor(l.ms) : 'var(--pv-mute)' }}>{!live ? l ? t('数据过期') : t('待采集') : l.ms > 0 ? l.ms.toFixed(l.ms < 1 ? 1 : 0) + ' ms' : t('超时')}</b></div>
          <Cells values={l?.spark ?? noSamples} losses={l?.sparkLoss} start={l?.sparkStart} />
        </div>
        <div className="pvk-qc">
          <div className="pvk-qh"><span>{t('失败率')}</span><b style={{ color: live ? lossColor(l.loss) : 'var(--pv-mute)' }}>{live ? l.loss.toFixed(1) + '%' : '—'}</b></div>
          <Cells values={l?.sparkLoss ?? noSamples} start={l?.sparkStart} loss />
        </div>
      </div>
    })}
    {ts.length > 3 && <div className="pvk-more">{t('另有 {n} 个目标，点击查看', { n: ts.length - 3 })}</div>}
  </div>
}

// One resource cell of the two-column grid: label + big percentage, usage
// bar, and a sub-line (load averages, used / total, …).
function ResCell({ label, value, valueText, sub }: { label: string; value: number | null; valueText?: string; sub?: string }) {
  return <div className="pvk-cell">
    <div className="pvk-ch"><span>{label}</span><b>{valueText ?? (value == null ? '—' : value.toFixed(1) + '%')}</b></div>
    <span className="pv-track"><i style={{ width: (value == null ? 0 : percent(value)) + '%', background: usageColor(value ?? 0) }} /></span>
    {sub != null && <div className="pvk-sub">{sub}</div>}
  </div>
}

// Memoised: the probe feed refreshes every couple of seconds and the clock
// ticks on its own, but a card only needs to re-render when its own node data
// or the freshness boundary it shows actually changed.
export const NodeProbeCard = memo(function NodeProbeCard({ n, targets, onOpen, view, now, showTraffic }: { n: ProbeNode; targets: ProbeTarget[]; onOpen: (id: string) => void; view: ProbeView; now: number; showTraffic: boolean }) {
  const fresh = freshTelemetry(n, now)
  const cpu = fresh ? n.cpu : null, mem = fresh ? n.mem : null, disk = fresh && (n.diskTotal ?? 0) > 0 ? n.disk : null
  const memUsed = usedBytes(mem, n.memTotal), diskUsed = usedBytes(disk, n.diskTotal), swapUsed = usedBytes(n.swap, n.swapTotal)
  const trafficPct = n.netLimit > 0 ? 100 * n.netUsed / n.netLimit : null
  const conns: string[] = []
  if (fresh) {
    if (finiteNum(n.processes)) conns.push(t('进程') + ' ' + n.processes)
    if (finiteNum(n.tcpConns)) conns.push('TCP ' + n.tcpConns)
    if (finiteNum(n.udpConns)) conns.push('UDP ' + n.udpConns)
  }
  return <button type="button" className={'pvk-card' + (!n.online ? ' off' : attention(n, now) ? ' attention' : '')} onClick={() => onOpen(n.id)} aria-label={t('查看节点 {name}', { name: n.name })}>
    <div className="pv-hd"><i className={'pv-health-dot ' + probeState(n, now)} aria-hidden="true" /><span className="pv-flag"><CountryFlag code={n.flag} fallback="◎" /></span><span className="pv-identity"><strong className="pv-name"><FlagText>{n.name}</FlagText></strong><span className="pv-region">{n.region || n.arch || '—'}</span></span><ProbeBadge n={n} now={now} /></div>
    <NodeBadges n={n} now={now} />
    {fresh && <div className="pvk-uprow"><span className="pvk-pill">{t('在线 {time}', { time: uptime(n.uptime) })}</span></div>}
    {view === 'ring' ? <><div className="pv-rings"><Ring label="CPU" value={cpu} /><Ring label="RAM" value={mem} /><Ring label="DISK" value={disk} /></div>{fresh && hasSwap(n) && <div className="pv-rows"><Meter label="Swap" value={n.swap ?? null} /></div>}</> : <>
      <div className="pvk-res">
        <ResCell label="CPU" value={cpu} sub={fresh ? loadText(n) : undefined} />
        <ResCell label={t('内存')} value={mem} sub={memUsed != null ? bytes(memUsed) + ' / ' + bytes(n.memTotal) : undefined} />
        <ResCell label={t('硬盘')} value={disk} sub={diskUsed != null ? bytes(diskUsed) + ' / ' + bytes(n.diskTotal) : undefined} />
        {showTraffic && <ResCell label={t('流量')} value={trafficPct} valueText={trafficPct == null ? '∞' : undefined} sub={bytes(n.netUsed) + ' / ' + (n.netLimit > 0 ? bytes(n.netLimit) : '∞')} />}
      </div>
      {fresh && hasSwap(n) && <div className="pvk-res one"><ResCell label="Swap" value={n.swap ?? null} sub={swapUsed != null ? bytes(swapUsed) + ' / ' + bytes(n.swapTotal) : undefined} /></div>}
    </>}
    <div className="pvk-net">
      <div className="pvk-net-g"><small>{t('速率')}</small><span className="pv-up">↑ {fresh ? bps(n.txBps) : '—'}</span><span className="pv-dn">↓ {fresh ? bps(n.rxBps) : '—'}</span></div>
      {(finiteNum(n.netTx) || finiteNum(n.netRx)) && <div className="pvk-net-g"><small>{t('累计')}</small><span>↑ {bytes(n.netTx)}</span><span>↓ {bytes(n.netRx)}</span></div>}
    </div>
    <LatencyRows n={n} targets={targets} now={now} />
    <div className="pvk-foot"><span>{conns.length ? conns.join(' · ') : !fresh ? (n.lastSeen ? datetime(n.lastSeen) : t('等待上报')) : ''}</span><span className="pvk-go">{t('查看详情')} ↗</span></div>
  </button>
})

export function ProbeSummary({ nodes, now, showTraffic }: { nodes: ProbeNode[]; now: number; showTraffic: boolean }) {
  const on = nodes.filter((n) => n.online), fresh = nodes.filter((n) => freshTelemetry(n, now)), stale = on.length - fresh.length
  const rx = fresh.reduce((a, n) => a + n.rxBps, 0), tx = fresh.reduce((a, n) => a + n.txBps, 0)
  const cpu = fresh.length ? fresh.reduce((a, n) => a + n.cpu, 0) / fresh.length : null
  const mem = fresh.length ? fresh.reduce((a, n) => a + n.mem, 0) / fresh.length : null
  const regions = new Set(nodes.map((n) => n.flag).filter(Boolean)).size
  const offline = nodes.length - on.length
  const tile = (label: string, value: string, hint: string, danger = false) => <div className="pv-tile"><div className="k">{label}</div><div className={'v' + (danger ? ' danger' : '')}>{value}</div><div className="pv-tile-hint">{hint}</div></div>
  return <div className="pv-sum">
    {tile(t('在线节点'), `${on.length} / ${nodes.length}`, t('离线 {off} · 数据滞后 {stale}', { off: offline, stale }), offline > 0)}
    {tile(t('总接收速率'), fresh.length ? bps(rx) : '—', t('仅统计有效上报'))}
    {tile(t('总发送速率'), fresh.length ? bps(tx) : '—', t('仅统计有效上报'))}
    {tile(t('平均 CPU'), cpu == null ? '—' : cpu.toFixed(1) + '%', t('有效上报 {n} 台', { n: fresh.length }))}
    {tile(t('平均内存'), mem == null ? '—' : mem.toFixed(1) + '%', t('有效上报 {n} 台', { n: fresh.length }))}
    {showTraffic ? tile(t('本期流量'), bytes(nodes.reduce((a, n) => a + n.netUsed, 0)), t('按各节点计费周期统计')) : tile(t('覆盖地区'), String(regions), t('按公开节点统计'))}
  </div>
}

function connCell(n: ProbeNode, fresh: boolean) {
  if (!fresh) return '—'
  const parts: string[] = []
  if (finiteNum(n.processes)) parts.push(String(n.processes))
  const conns: string[] = []
  if (finiteNum(n.tcpConns)) conns.push('TCP ' + n.tcpConns)
  if (finiteNum(n.udpConns)) conns.push('UDP ' + n.udpConns)
  if (!parts.length && !conns.length) return '—'
  return <>{parts.length > 0 && <span>{parts.join('')}</span>}{conns.length > 0 && <><br /><small className="pv-muted">{conns.join(' · ')}</small></>}</>
}

export function ProbeTable({ nodes, targets, onOpen, now, showTraffic }: { nodes: ProbeNode[]; targets: ProbeTarget[]; onOpen: (id: string) => void; now: number; showTraffic: boolean }) {
  const mini = (v: number | null) => <span className="pv-mini"><span className="pv-track"><i style={{ width: (v == null ? 0 : percent(v)) + '%', background: usageColor(v ?? 0) }} /></span>{v == null ? '—' : v.toFixed(0) + '%'}</span>
  return <div className="pv-scroll"><table className="pv-table"><thead><tr><th>{t('节点')}</th><th>{t('状态')}</th><th>CPU</th><th>RAM</th><th>DISK</th><th>{t('负载')}</th><th>Swap</th><th>{t('接收 / 发送')}</th><th>{t('进程/连接')}</th>{showTraffic && <th>{t('本期流量')}</th>}<th>{t('网络质量')}</th><th>{t('运行')}</th></tr></thead><tbody>{nodes.map((n) => {
    const fresh = freshTelemetry(n, now)
    return <tr key={n.id}><td><button className="pv-node-link" onClick={() => onOpen(n.id)}><CountryFlag code={n.flag} /> <FlagText>{n.name}</FlagText></button></td><td><ProbeBadge n={n} now={now} /></td><td>{mini(fresh ? n.cpu : null)}</td><td>{mini(fresh ? n.mem : null)}</td><td>{mini(fresh && (n.diskTotal ?? 0) > 0 ? n.disk : null)}</td><td>{fresh ? loadText(n) : '—'}</td><td>{fresh && hasSwap(n) ? mini(n.swap ?? null) : '—'}</td><td><span className="pv-dn">↓ {fresh ? bps(n.rxBps) : '—'}</span><br /><span className="pv-up">↑ {fresh ? bps(n.txBps) : '—'}</span></td>{showTraffic && <td>{bytes(n.netUsed)}{n.netLimit > 0 && <small className="pv-muted"> / {bytes(n.netLimit)}</small>}</td>}<td>{connCell(n, fresh)}</td><td><div className="pv-pings">{nodeTargets(n, targets).map((tg) => { const l = n.latency[tg.id], live = n.online && freshLatency(l, now); return <span key={tg.id} title={tg.name} style={{ color: live ? pingColor(l.ms) : 'var(--pv-mute)' }}>{tg.name} {live ? l.ms > 0 ? l.ms.toFixed(l.ms < 1 ? 1 : 0) + ' ms' : t('超时') : '—'}</span> })}</div></td><td>{fresh ? uptime(n.uptime) : '—'}</td></tr>
  })}</tbody></table></div>
}
