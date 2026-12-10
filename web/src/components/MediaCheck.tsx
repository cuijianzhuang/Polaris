import { get, post } from '../api'
import { datetime } from '../format'
import { t } from '../i18n'
import { GlassButton } from './glass'
import { Empty, useAction, useLoad } from './ui'

// Streaming/AI unlock checks (design docs/design/media-unlock-check.md).
// The panel stores the latest verdict per node and address family; this
// file renders the list badges and the detail card.

export type MediaServiceResult = { status: string; region?: string; detail?: string }
export type MediaFamilyResult = { exitIp?: string; services: Record<string, MediaServiceResult>; checkedAt: string }
export type MediaBulk = { nodes: Record<string, Record<string, MediaFamilyResult>> }
type MediaView = {
  nodeId: string; supported: boolean; online: boolean
  customServices?: { key: string; name: string }[]
  families: { family: string; exitIp?: string; services: Record<string, MediaServiceResult>; checkedAt: string; durationMs: number; via?: Record<string, MediaServiceResult>; viaExitIp?: string }[]
  checkedAt?: string; cooldownSeconds?: number
}

export const MEDIA_SERVICES: { key: string; short: string; name: string }[] = [
  { key: 'netflix', short: 'NF', name: 'Netflix' },
  { key: 'disney', short: 'DP', name: 'Disney+' },
  { key: 'youtube', short: 'YT', name: 'YouTube' },
  { key: 'tiktok', short: 'TT', name: 'TikTok' },
  { key: 'chatgpt', short: 'GPT', name: 'ChatGPT' },
  { key: 'bilibili', short: 'Bili', name: 'Bilibili' },
  { key: 'hbo', short: 'HBO', name: 'HBO / Max' },
]

export const mediaStatusText = (status: string) => ({
  full: t('全解锁'), partial: t('部分可用'), blocked: t('已封锁'),
  unreachable: t('不可达'), error: t('检测异常'),
}[status] ?? status)

const mediaStatusCls = (status: string) => status === 'full' ? 'ok' : status === 'partial' || status === 'error' ? 'warn' : status === 'blocked' ? 'bad' : ''

// MediaBadges is the compact per-service verdict row for the node list.
// IPv4 wins when both families have results; the tooltip carries both.
export function MediaBadges({ data }: { data?: Record<string, MediaFamilyResult> }) {
  if (!data) return null
  const fam = data.v4 ?? data.v6
  if (!fam) return null
  const extra = Object.keys(fam.services ?? {}).filter((k) => !MEDIA_SERVICES.some((sv) => sv.key === k))
    .map((k) => ({ key: k, short: k, name: k }))
  const svcList = [...MEDIA_SERVICES, ...extra]
  const tip = (label: string, f?: MediaFamilyResult) => f ? svcList.map((sv) => {
    const r = f.services?.[sv.key]
    return r ? `${label} ${sv.name}：${mediaStatusText(r.status)}${r.region ? ' · ' + r.region : ''}` : ''
  }).filter(Boolean).join('\n') : ''
  const title = [tip('IPv4', data.v4), tip('IPv6', data.v6)].filter(Boolean).join('\n') +
    (fam.checkedAt ? `\n${t('检测于')} ${datetime(fam.checkedAt)}` : '')
  return (
    <span className="mbadges" title={title}>
      {svcList.map((sv) => {
        const r = fam.services?.[sv.key]
        if (!r) return null
        return <span key={sv.key} className={'mbadge ' + mediaStatusCls(r.status)}>{sv.short}{r.region ? ' ' + r.region : ''}</span>
      })}
    </span>
  )
}

export function MediaCheckPanel({ nodeId }: { nodeId: string }) {
  const info = useLoad((signal) => get<MediaView>(`/nodes/${nodeId}/media-check`, signal), [nodeId])
  const { busy, run } = useAction()
  const view = info.data
  const svcList = [...MEDIA_SERVICES, ...((view?.customServices ?? []).map((c) => ({ key: c.key, short: c.name, name: c.name })))]
  const trigger = async () => {
    const v = await run(() => post<MediaView>(`/nodes/${nodeId}/media-check`, {}), t('检测完成'))
    if (v) info.reload()
  }
  return (
    <div className="ops-stack">
      {info.error && <div className="note warn" role="alert">{info.error}<button className="link" onClick={info.reload}>{t('重试')}</button></div>}
      {view && !view.supported && <div className="note">{t('节点 Agent 不支持流媒体检测，请先升级 Agent。')}</div>}
      {view?.supported && view.families.length === 0 && <Empty>{t('尚未检测')}</Empty>}
      {view?.families.map((f) => (
        <div key={f.family} className="ops-stack" style={{ gap: 6 }}>
          <div className="row" style={{ justifyContent: 'space-between' }}>
            <strong>{f.family === 'v6' ? 'IPv6' : 'IPv4'}{f.exitIp ? <span className="mono small mute" style={{ marginLeft: 8 }}>{f.exitIp}</span> : null}{f.viaExitIp ? <span className="mono small mute" style={{ marginLeft: 8 }}>{t('经解锁出口')} {f.viaExitIp}</span> : null}</strong>
            <span className="small mute">{datetime(f.checkedAt)}</span>
          </div>
          <table className="rtable">
            <tbody>
              {svcList.map((sv) => {
                const r = f.services?.[sv.key]
                const vr = f.via?.[sv.key]
                return (
                  <tr key={sv.key}>
                    <td style={{ fontWeight: 500 }}>{sv.name}</td>
                    <td>{r ? <span className={'st ' + mediaStatusCls(r.status)}>{mediaStatusText(r.status)}</span> : <span className="mute">—</span>}</td>
                    <td className="mono">{r?.region || '—'}</td>
                    <td>{f.via ? (vr ? <span className={'st ' + mediaStatusCls(vr.status)} title={t('经解锁路径')}>{mediaStatusText(vr.status)}{vr.region ? ' · ' + vr.region : ''}</span> : <span className="mute">—</span>) : null}</td>
                    <td className="small mute">{vr?.detail || r?.detail || ''}</td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      ))}
      {view?.supported && (
        <div className="row">
          <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !view.online || (view.cooldownSeconds ?? 0) > 0} onClick={trigger}>
            {busy ? t('检测中…') : t('重新检测')}
          </GlassButton>
          {!view.online && <span className="small mute">{t('节点离线')}</span>}
          {view.online && (view.cooldownSeconds ?? 0) > 0 && <span className="small mute">{t('{n} 秒后可再次检测', { n: view.cooldownSeconds })}</span>}
        </div>
      )}
    </div>
  )
}
