import { useState } from 'react'
import { Link } from 'react-router-dom'
import { del, get, post } from '../api'
import { useNodes } from '../App'
import { VPNCASettings } from '../components/VPNCASettings'
import { Empty, PageHeader, Toolbar, useAction, useConfirm, useLoad } from '../components/ui'
import { ago, date, daysLeft } from '../format'
import { t } from '../i18n'
import type { Inbound } from '../types'

// The OpenVPN module page: CA state (the shared VPNCASettings block,
// also used by the settings tab), every openvpn inbound across nodes,
// and the panel-wide client certificate roster. Per-user issue lives
// in the user drawer; the roster covers reissue / revoke.

type RosterRow = {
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

type SessionRow = {
  userId: string; username: string; email: string; vpnUsername: string
  inboundId: string; inboundTag: string; nodeId: string; nodeName: string
  virtualIp: string; lastSeen: string
}

export default function OpenVPN() {
  const { nodes } = useNodes()
  const inbounds = useLoad((signal) => get<Inbound[]>('/inbounds?core=openvpn', signal))
  const roster = useLoad((signal) => get<RosterRow[]>('/openvpn/certs', signal))
  const sessions = useLoad((signal) => get<SessionRow[]>('/openvpn/sessions', signal))
  const { busy, run } = useAction()
  const confirm = useConfirm()
  const [q, setQ] = useState('')
  // Remount the CA block after roster mutations so its active /
  // revoked counters refresh with the roster.
  const [caEpoch, setCaEpoch] = useState(0)

  const nodeHost = (id: string) => {
    const n = nodes.find((x) => x.id === id)
    return n?.domain || n?.publicIpv4 || n?.address || ''
  }
  const needle = q.trim().toLowerCase()
  const rows = (roster.data ?? []).filter((r) => !needle ||
    r.username.toLowerCase().includes(needle) ||
    r.vpnUsername.toLowerCase().includes(needle) ||
    r.serial.toLowerCase().includes(needle))

  const afterMutation = () => { roster.reload(); setCaEpoch((e) => e + 1) }

  // Certificates inside the 30-day warning window (design §11 Q7:
  // warn ahead, never silently auto-renew).
  const expiring = (roster.data ?? []).filter((r) => {
    if (r.status !== 'active') return false
    const d = daysLeft(r.expiresAt)
    return d !== null && d <= 30
  })

  return (
    <>
      <PageHeader title={t('OpenVPN')} sub={t('远程接入 VPN 模块：面板统一 CA 签发用户证书，节点只跑开源 openvpn 守护进程；用户在用户中心下载 .ovpn 即可连接')}>
        <Link className="btn md" to="/inbounds">{t('去入站页新建')}</Link>
      </PageHeader>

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

      <section className="card">
        <h2>{t('CA 状态')}</h2>
        <VPNCASettings key={caEpoch} />
      </section>

      <section className="card flush scroll">
        <h2 style={{ padding: '16px 20px 0' }}>{t('OpenVPN 入站')}</h2>
        {inbounds.data?.length === 0 ? <Empty>{t('还没有 OpenVPN 入站。在入站页新建入站时选择 OpenVPN 内核（节点需先安装 OpenVPN）。')}</Empty> : (
          <table className="rtable">
            <thead><tr><th>{t('名称')}</th><th>{t('节点')}</th><th>{t('端点')}</th><th>{t('协议')}</th><th>{t('认证')}</th><th>{t('静态 IP')}</th><th>{t('用户')}</th><th>{t('状态')}</th></tr></thead>
            <tbody>
              {(inbounds.data ?? []).map((inb) => {
                const host = nodeHost(inb.nodeId)
                return (
                  <tr key={inb.id}>
                    <td className="rt-head" style={{ fontWeight: 500 }}>
                      <Link to={`/inbounds?node=${encodeURIComponent(inb.nodeId)}&inbound=${encodeURIComponent(inb.id)}`}>{inb.tag}</Link>
                      {inb.remark && <span className="small mute"> {inb.remark}</span>}
                    </td>
                    <td data-label={t('节点')}>{inb.nodeName}</td>
                    <td data-label={t('端点')} className="mono">{host ? `${host}:${inb.port}` : `:${inb.port}`}</td>
                    <td data-label={t('协议')}>{inb.transport?.type === 'tcp' ? 'TCP' : 'UDP'}</td>
                    <td data-label={t('认证')}>{inb.protocol?.ovpnMode === 'certpass' ? t('证书 + 密码') : t('纯证书')}</td>
                    <td data-label={t('静态 IP')}>{inb.protocol?.ovpnStaticIp ? t('开') : t('关')}</td>
                    <td data-label={t('用户')} className="mono">{inb.userCount}</td>
                    <td data-label={t('状态')}>{inb.enabled ? <span className="tag">{t('启用')}</span> : <span className="tag off">{t('禁用')}</span>}</td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        )}
      </section>

      <section className="card flush scroll">
        <h2 style={{ padding: '16px 20px 0' }}>{t('在线会话')}</h2>
        {sessions.data?.length === 0 ? <Empty>{t('当前没有用户连接 OpenVPN 入站。')}</Empty> : (
          <table className="rtable">
            <thead><tr><th>{t('用户')}</th><th>{t('入站')}</th><th>{t('节点')}</th><th>{t('虚拟 IP')}</th><th>{t('最近活跃')}</th></tr></thead>
            <tbody>
              {(sessions.data ?? []).map((r) => (
                <tr key={r.userId + r.inboundId + r.virtualIp}>
                  <td className="rt-head" style={{ fontWeight: 500 }}>{r.username}
                    {r.email && <span className="small mute"> {r.email}</span>}
                  </td>
                  <td data-label={t('入站')}>{r.inboundTag}</td>
                  <td data-label={t('节点')}>{r.nodeName}</td>
                  <td data-label={t('虚拟 IP')} className="mono">{r.virtualIp}</td>
                  <td data-label={t('最近活跃')} className="mono">{ago(r.lastSeen)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>

      <section className="card flush scroll">
        <h2 style={{ padding: '16px 20px 0' }}>{t('证书名册')}</h2>
        <div style={{ padding: '0 20px' }}>
          <Toolbar label={t('证书名册')}>
            <input className="input search" style={{ width: 'auto' }} placeholder={t('搜索用户 / VPN 用户名 / 序列号')} value={q} onChange={(e) => setQ(e.target.value)} aria-label={t('搜索证书')} />
            <span className="small mute">{t('共 {n} 张', { n: rows.length })}</span>
          </Toolbar>
        </div>
        {roster.data?.length === 0 ? <Empty>{t('还没有签发过 OpenVPN 证书。在用户抽屉里给用户签发，或让用户在用户中心下载 .ovpn（首次下载自动签发）。')}</Empty> : (
          <table className="rtable">
            <thead><tr><th>{t('用户')}</th><th>{t('VPN 用户名')}</th><th>{t('序列号')}</th><th>{t('状态')}</th><th>{t('签发')}</th><th>{t('到期')}</th><th>{t('可用入站')}</th><th></th></tr></thead>
            <tbody>
              {rows.map((r) => (
                <tr key={r.serial + r.userId}>
                  <td className="rt-head" style={{ fontWeight: 500 }}>{r.username}
                    {r.email && <span className="small mute"> {r.email}</span>}
                    {r.deviceName && <span className="small mute"> · {r.deviceName}</span>}
                  </td>
                  <td data-label={t('VPN 用户名')} className="mono">{r.vpnUsername}</td>
                  <td data-label={t('序列号')} className="mono" title={r.serial}>{r.serial.slice(0, 12)}…</td>
                  <td data-label={t('状态')}>{r.status === 'active' ? <span className="tag">{statusLabel[r.status]}</span> : <span className="tag off">{statusLabel[r.status]}</span>}</td>
                  <td data-label={t('签发')} className="mono">{date(r.issuedAt)}</td>
                  <td data-label={t('到期')} className="mono">{date(r.expiresAt)}</td>
                  <td data-label={t('可用入站')} className="mono">{r.inboundCount}</td>
                  <td className="rt-actions" style={{ textAlign: 'right' }}>
                    {r.status === 'active' && <>
                      <button className="link" type="button" disabled={busy} onClick={async () => {
                        if (await confirm(t('给 {name} 重签证书？旧证书立即吊销，用户需重新下载 .ovpn。', { name: r.username })))
                          run(async () => { await post(`/users/${r.userId}/ovpn-cert/reissue`, {}); afterMutation() }, t('证书已重签'))
                      }}>{t('重签')}</button>
                      <button className="link" type="button" style={{ color: 'var(--bad)', marginLeft: 12 }} disabled={busy} onClick={async () => {
                        if (await confirm(t('吊销 {name} 的 OpenVPN 证书？该用户将立即无法连接。', { name: r.username }), { danger: true }))
                          run(async () => { await del(`/users/${r.userId}/ovpn-cert`); afterMutation() }, t('证书已吊销'))
                      }}>{t('吊销')}</button>
                    </>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>
    </>
  )
}
