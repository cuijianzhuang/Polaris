import { useState } from 'react'
import { get } from '../api'
import { GlassButton } from '../components/glass'
import { PageSizeSelect, usePageSize } from '../components/PageSize'
import { Empty, PageHeader, Toolbar, useLoad, usePoll } from '../components/ui'
import { datetime } from '../format'
import { t } from '../i18n'
import type { User } from '../types'

// Remote desktop session ledger (design remote-desktop §10/§13):
// the admin read-only view over GET /rd-sessions — who controlled
// whom, over which path, under which consent mode, and how it
// ended. The rd_sessions table is the audit itself, so this page
// deliberately offers no intervention (no terminate in this
// batch); rows converge lazily on the control plane.

type RDSessionRow = {
  id: string
  controllerUserId: string
  controllerUsername: string
  controllerDeviceId: string
  controllerDeviceName: string
  hostUserId: string
  hostUsername: string
  hostDeviceId: string
  hostDeviceName: string
  inboundId: string
  inboundTag: string
  path: string
  consentMode: string
  status: string
  reason: string
  createdAt: string
  startedAt?: string | null
  endedAt?: string | null
}

const statusLabel: Record<string, string> = {
  pending: t('等待确认'),
  accepted: t('进行中'),
  rejected: t('已拒绝'),
  timeout: t('已超时'),
  ended: t('已结束'),
  terminated: t('已终止'),
}

const pathLabel: Record<string, string> = {
  'wg-direct': t('WG 直连'),
  'wg-relay': t('WG 中继'),
  'ovpn-relay': t('OpenVPN 中继'),
}

const consentLabel: Record<string, string> = {
  confirm: t('每次确认'),
  password: t('无人值守密码'),
  tempcode: t('临时验证码'),
}

function deviceLabel(name: string, id: string): string {
  const base = name || (id ? t('未命名设备') : '—')
  return id ? `${base} · ~${id.slice(-8)}` : base
}

function pad2(n: number): string {
  return String(n).padStart(2, '0')
}

// Duration of the connected phase; a live session counts up to
// now. Sessions that never connected have no duration.
function durationText(r: RDSessionRow): string {
  if (!r.startedAt) return '—'
  const start = new Date(r.startedAt).getTime()
  const end = r.endedAt ? new Date(r.endedAt).getTime() : Date.now()
  const sec = Math.max(0, Math.round((end - start) / 1000))
  return `${pad2(Math.floor(sec / 3600))}:${pad2(Math.floor((sec % 3600) / 60))}:${pad2(sec % 60)}`
}

export default function RemoteDesktop() {
  const [pageSize, setPageSize] = usePageSize()
  const [page, setPage] = useState(0)
  const [userId, setUserId] = useState('')
  const [status, setStatus] = useState('')
  const [deviceId, setDeviceId] = useState('')

  const users = useLoad<{ items: User[]; total: number }>(() => get('/users?limit=200&offset=0'), [])
  const sessions = useLoad<{ items: RDSessionRow[]; total: number }>(() => {
    const params = new URLSearchParams({ limit: String(pageSize), offset: String(page * pageSize) })
    if (userId) params.set('userId', userId)
    if (status) params.set('status', status)
    if (deviceId.trim()) params.set('deviceId', deviceId.trim())
    return get(`/rd-sessions?${params}`)
  }, [page, pageSize, userId, status, deviceId])
  usePoll(sessions.reload, 15000)

  const rows = sessions.data?.items ?? []
  const total = sessions.data?.total ?? 0
  const pages = Math.max(1, Math.ceil(total / pageSize))
  const applyFilter = (fn: () => void) => { fn(); setPage(0) }

  return (
    <div>
      <PageHeader title={t('远程桌面')} sub={t('自研客户端之间的远程桌面会话台账：谁在什么时间、经哪条路径、以什么同意方式连接了谁。本页只读，不提供干预操作；待确认请求 30 秒未响应会自动记为超时。')} />
      <section className="card">
        <Toolbar>
          <select className="input" style={{ width: 'auto' }} value={userId} onChange={(e) => applyFilter(() => setUserId(e.target.value))} aria-label={t('全部用户')}>
            <option value="">{t('全部用户')}</option>
            {(users.data?.items ?? []).map((u) => <option key={u.id} value={u.id}>{u.username}</option>)}
          </select>
          <select className="input" style={{ width: 'auto' }} value={status} onChange={(e) => applyFilter(() => setStatus(e.target.value))} aria-label={t('全部状态')}>
            <option value="">{t('全部状态')}</option>
            {Object.entries(statusLabel).map(([v, label]) => <option key={v} value={v}>{label}</option>)}
          </select>
          <input className="input" style={{ width: 200 }} value={deviceId} onChange={(e) => applyFilter(() => setDeviceId(e.target.value))} placeholder={t('按设备 ID 筛选')} aria-label={t('按设备 ID 筛选')} />
          <span className="spacer" />
          <span className="sub">{t('共 {n} 条', { n: total })}</span>
        </Toolbar>
        {sessions.error && <div className="banner err">{sessions.error}</div>}
        <div className="tbl-wrap"><table className="rtable">
          <thead><tr>
            <th>{t('主控')}</th><th>{t('被控')}</th><th>{t('入站')}</th><th>{t('路径')}</th><th>{t('同意方式')}</th><th>{t('状态')}</th><th>{t('发起时间')}</th><th>{t('连接时长')}</th>
          </tr></thead>
          <tbody>
            {rows.map((r) => (
              <tr key={r.id}>
                <td>
                  <div>{r.controllerUsername || r.controllerUserId}</div>
                  <div className="sub mono" title={r.controllerDeviceId}>{deviceLabel(r.controllerDeviceName, r.controllerDeviceId)}</div>
                </td>
                <td>
                  <div>{r.hostUsername || r.hostUserId}</div>
                  <div className="sub mono" title={r.hostDeviceId}>{deviceLabel(r.hostDeviceName, r.hostDeviceId)}</div>
                </td>
                <td>{r.inboundTag || '—'}</td>
                <td>{r.path ? (pathLabel[r.path] ?? r.path) : '—'}</td>
                <td>{r.consentMode ? (consentLabel[r.consentMode] ?? r.consentMode) : '—'}</td>
                <td>
                  <span className={r.status === 'accepted' || r.status === 'pending' ? 'tag' : 'tag off'}>{statusLabel[r.status] ?? r.status}</span>
                  {r.reason && <div className="sub mono">{r.reason}</div>}
                </td>
                <td>{datetime(r.createdAt)}</td>
                <td className="mono">{durationText(r)}</td>
              </tr>
            ))}
            {rows.length === 0 && <tr><td colSpan={8}><Empty>{t('还没有远程桌面会话记录。')}</Empty></td></tr>}
          </tbody>
        </table></div>
        <div className="row" style={{ marginTop: 10 }}>
          <PageSizeSelect value={pageSize} onChange={(n) => { setPageSize(n); setPage(0) }} />
          <span className="spacer" />
          <GlassButton disabled={page <= 0} onClick={() => setPage(page - 1)}>{t('上一页')}</GlassButton>
          <span className="sub">{t('第 {page} / {pages} 页', { page: page + 1, pages })}</span>
          <GlassButton disabled={page + 1 >= pages} onClick={() => setPage(page + 1)}>{t('下一页')}</GlassButton>
        </div>
      </section>
    </div>
  )
}
