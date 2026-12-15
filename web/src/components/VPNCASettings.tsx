import { useState } from 'react'
import { del, get, post, put } from '../api'
import { GlassButton } from './glass'
import { Field, useConfirm, useLoad, useToast } from './ui'
import { date } from '../format'
import { t } from '../i18n'

type CAInfo = {
  fingerprint: string
  createdAt: string
  expiresAt: string
  activeCerts: number
  revokedCerts: number
  previous?: { fingerprint: string; expiresAt: string }
}

/** OpenVPN CA status and rotation (design openvpn-module §5):
 * rotation runs both CAs in parallel trust until the admin retires
 * the old one; clients then re-download their profiles. */
export function VPNCASettings() {
  const data = useLoad((signal) => get<CAInfo>('/settings/vpn-ca', signal))
  const settings = useLoad((signal) => get<Record<string, any>>('/settings', signal))
  const toast = useToast()
  const confirm = useConfirm()
  const [busy, setBusy] = useState(false)
  const info = data.data
  const act = async (fn: () => Promise<unknown>, ok: string) => {
    setBusy(true)
    try { await fn(); toast(ok); data.reload() } catch (e) { toast(e instanceof Error ? e.message : String(e), true) } finally { setBusy(false) }
  }
  if (!info) {
    if (data.error) return (
      <div className="note bad" role="alert">{t('CA 状态加载失败，请重试')} <button className="link" type="button" disabled={data.loading} onClick={data.reload}>{t('重试')}</button></div>
    )
    // Same shape as the loaded block: the CA field with its
    // key/value rows as shimmer bars, so the card does not jump
    // when the data lands.
    return (
      <div style={{ display: 'grid', gap: 12 }} aria-busy="true" aria-label={t('加载中')}>
        <Field label={t('OpenVPN CA')} full hint={t('面板统一的 VPN CA：所有 OpenVPN 用户证书与入站服务端证书都由它签发。CA 私钥只保存在面板内，永不下发节点。')}>
          <div className="kv">
            <dt>{t('指纹')}</dt><dd><span className="skeleton" style={{ width: 280, maxWidth: '100%' }} /></dd>
            <dt>{t('创建时间')}</dt><dd><span className="skeleton" style={{ width: 110 }} /></dd>
            <dt>{t('到期')}</dt><dd><span className="skeleton" style={{ width: 110 }} /></dd>
            <dt>{t('证书')}</dt><dd><span className="skeleton" style={{ width: 170 }} /></dd>
          </div>
        </Field>
      </div>
    )
  }
  return (
    <div style={{ display: 'grid', gap: 12 }}>
      <Field label={t('OpenVPN CA')} full hint={t('面板统一的 VPN CA：所有 OpenVPN 用户证书与入站服务端证书都由它签发。CA 私钥只保存在面板内，永不下发节点。')}>
        <div className="kv">
          <dt>{t('指纹')}</dt><dd className="mono">{info.fingerprint}</dd>
          <dt>{t('创建时间')}</dt><dd>{date(info.createdAt)}</dd>
          <dt>{t('到期')}</dt><dd>{date(info.expiresAt)}</dd>
          <dt>{t('证书')}</dt><dd>{t('有效 {a} 张 · 已吊销 {r} 张', { a: info.activeCerts, r: info.revokedCerts })}</dd>
        </div>
      </Field>
      {info.previous ? (
        <Field label={t('轮换进行中')} full hint={t('旧 CA 仍在并行信任中：新签证书走新 CA，旧证书继续可用。确认客户端都已换用新配置后，退役旧 CA。')}>
          <div className="kv">
            <dt>{t('旧 CA 指纹')}</dt><dd className="mono">{info.previous.fingerprint}</dd>
            <dt>{t('旧 CA 到期')}</dt><dd>{date(info.previous.expiresAt)}</dd>
          </div>
          <div className="row" style={{ marginTop: 8 }}>
            <GlassButton size="sm" danger disabled={busy} onClick={async () => { if (await confirm(t('退役旧 CA？仍在用旧证书的客户端将立即无法连接，必须重新下载配置。'), { danger: true })) act(() => del('/settings/vpn-ca/previous'), t('旧 CA 已退役')) }}>{t('退役旧 CA')}</GlassButton>
          </div>
        </Field>
      ) : (
        <Field label={t('轮换 CA')} full hint={t('轮换后新 CA 接管签发，旧 CA 进入并行信任；客户端重新下载 .ovpn 后即迁移到新 CA，旧 CA 退役前旧配置照常可用。')}>
          <GlassButton size="sm" disabled={busy} onClick={async () => { if (await confirm(t('开始轮换 CA？新签发的证书将改用新 CA，旧 CA 保持信任直到你手动退役。'))) act(() => post('/settings/vpn-ca/rotate', {}), t('CA 轮换已开始')) }}>{t('开始轮换')}</GlassButton>
        </Field>
      )}
      <Field label={t('证书到期告警')} full hint={t('开启后每小时扫描：用户证书、CA、轮换中的旧 CA 与入站服务端证书在到期前 30 天、7 天各通过现有通知通道（Telegram / 邮件 / Webhook）提醒一次，同一证书同一档位不重复发送。')}>
        <label className="chk"><input type="checkbox" disabled={busy || !settings.data}
          checked={(settings.data?.ovpn_cert_alert_enabled ?? 'true') !== 'false'}
          onChange={(e) => act(() => put('/settings', { ovpn_cert_alert_enabled: e.target.checked ? 'true' : 'false' }).then(() => settings.reload()), t('到期告警设置已保存'))} />{t('启用 OpenVPN 证书到期告警')}</label>
      </Field>
    </div>
  )
}
