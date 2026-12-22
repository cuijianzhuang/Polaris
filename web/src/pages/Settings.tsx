import AdminAccounts from '../components/AdminAccounts'
import {GlassButton, GlassFieldInput} from '../components/glass'
import { SettingsSaveBar, useSettingsDraft, useSettingsSave } from '../components/SettingsDrafts'
import { useLocation, useNavigate } from 'react-router-dom'
import Passkeys from '../components/Passkeys'
import AvatarSettings from '../components/AvatarSettings'
import { NotificationSettings, NetworkDatabaseSettings } from '../components/NetworkSettings'
import { ResourceAlertSettings } from '../components/ResourceAlertSettings'
import { UserNodesSettings } from '../components/UserNodesSettings'
import { UnlockSettings } from '../components/UnlockSettings'
import { GameSettings } from '../components/GameSettings'
import { VPNCASettings } from '../components/VPNCASettings'
import { ClientDistSettings } from '../components/ClientDistSettings'
import { useEffect, useRef, useState } from 'react'
import { get, post, put, setToken, takeOAuthResult } from '../api'
import { APITokens, LoginProtection, RecoveryCodesModal, Sessions, SSOProviders } from '../components/SecurityCards'
import { Icon } from '../components/Icons'
import { refreshBrand } from '../brand'
import { CopyBox, Field, QR, useAction, useConfirm, useLoad, useToast, PageHeader } from '../components/ui'
import { t } from '../i18n'
import { Access } from './settings/Access'
import { Appearance } from './settings/Appearance'
import { Backups } from './settings/Backups'
import { Cluster, OperationalHealth } from './settings/Cluster'
import { MailSettings } from './settings/MailSettings'
import { DefaultVersion, Updates } from './settings/Updates'
import AISettings from './settings/AISettings'
import './settings/Settings.css'

const settingTabs = [
  { id: 'general', label: t('常规'), hint: t('访问地址、标题、默认内核'), icon: <Icon.Gear /> },
  { id: 'security', label: t('账号安全'), hint: t('密码、二次验证、登录设备、登录防护'), icon: <Icon.Lock /> },
  { id: 'update', label: t('版本与更新'), hint: t('在线升级、自动更新'), icon: <Icon.Refresh /> },
  { id: 'backup', label: t('备份与恢复'), hint: t('自动备份、恢复'), icon: <Icon.Download /> },
  { id: 'network', label: t('网络检测'), hint: t('ASN、国家省市归属'), icon: <Icon.Globe /> },
  { id: 'unlock', label: t('解锁服务'), hint: t('DNS 解锁总开关、对外服务'), icon: <Icon.Globe /> },
  { id: 'game', label: t('游戏加速'), hint: t('总开关、自定义游戏目录'), icon: <Icon.Globe /> },
  { id: 'vpn', label: 'OpenVPN CA', hint: t('CA 状态、轮换与退役'), icon: <Icon.Lock /> },
  { id: 'notifications', label: t('通知策略'), hint: t('事件渠道、维护静默、告警合并'), icon: <Icon.Mail /> },
  { id: 'mail', label: t('邮件'), hint: t('SMTP、邮件提醒'), icon: <Icon.Mail /> },
  { id: 'ai', label: t('AI 助手'), hint: t('模型、知识库、诊断与客服'), icon: <Icon.Globe /> },
  { id: 'appearance', label: t('外观'), hint: t('主题与配色'), icon: <Icon.Sun /> },
]

export default function Settings() {
  const s = useLoad((signal) => get<Record<string, any>>('/settings', signal))
  const me = useLoad((signal) => get<{ username: string; totpEnabled: boolean; githubLogin?: string; recoveryCodesLeft?: number }>('/auth/me', signal))
  const [codes, setCodes] = useState<string[] | null>(null)
  const gh = useLoad((signal) => get<{ enabled: boolean; clientId: string; callbackUrl: string }>('/auth/github', signal))
  const [ghForm, setGhForm] = useState<{ id: string | null; secret: string }>({ id: null, secret: '' })
  const [ghSavedId, setGhSavedId] = useState<string | null>(null)
  const ghBaselineId = ghSavedId ?? gh.data?.clientId ?? ''
  const ghId = ghForm.id ?? ghBaselineId
  const ghDirty = !!ghForm.secret || (ghForm.id !== null && ghForm.id !== ghBaselineId)
  const toast = useToast()
  const confirm = useConfirm()
  useEffect(() => {
    const r = takeOAuthResult()
    if (r.bound) toast(t('已绑定 GitHub 账号 {name}', { name: r.bound }))
    if (r.ssoBound) toast(t('已绑定 {name}', { name: r.ssoBound }))
    if (r.error) toast(t('绑定失败：{error}', { error: r.error }), true)
    r.bound = r.error = r.ssoBound = undefined // shown once, not on every visit
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])
  const [f, setF] = useState<Record<string, string>>({})
  const [generalBaseline, setGeneralBaseline] = useState('')
  const generalSaver = useSettingsSave()
  const [pw, setPw] = useState({ old: '', new: '', again: '' })
  const [showPw, setShowPw] = useState(false)
  const [totp, setTotp] = useState<{ secret: string; url: string } | null>(null)
  const [code, setCode] = useState('')
  const { busy, run } = useAction()
  useEffect(() => {
    if (s.data) { const next = {
      site_title: s.data.site_title ?? '', sub_update_interval: s.data.sub_update_interval ?? '1', ovpn_max_devices_per_user: s.data.ovpn_max_devices_per_user ?? '5', ip_ban_minutes: s.data.ip_ban_minutes ?? '0',
      acme_email: s.data.acme_email ?? '', acme_cf_token: '', default_xray: s.data.default_xray || 'latest', default_singbox: s.data.default_singbox || 'latest', default_strongswan: s.data.default_strongswan || '6.2.0', default_openvpn: s.data.default_openvpn || '2.7.10', default_wireguard: s.data.default_wireguard || '0.0.20250522',
      ip_limit_trusted: s.data.ip_limit_trusted ?? '', shodan_api_key: '', usage_stats: s.data.usage_stats ?? 'true',
    }; setF(next); setGeneralBaseline(JSON.stringify(next)) }
  }, [s.data])
  const set = (k: string, v: string) => setF((x) => ({ ...x, [k]: v }))
  const settingsLocation = useLocation()
  const navigate = useNavigate()
  const tab = settingTabs.some((item) => '#' + item.id === settingsLocation.hash) ? settingsLocation.hash.slice(1) : 'general'
  const generalDirty = !!generalBaseline && JSON.stringify(f) !== generalBaseline
  const saveGeneral = async () => {
    if (!generalDirty) return true
    if (generalSaver.busy || s.loading || !s.data) return false
    return generalSaver.run(async () => { await put('/settings', f); setGeneralBaseline(JSON.stringify(f)); s.reload(); refreshBrand() })
  }
  useSettingsDraft({ label: t('常规'), dirty: tab === 'general' && generalDirty, busy: generalSaver.busy, save: saveGeneral, discard: () => setF(JSON.parse(generalBaseline || '{}')) })
  // Browsers may autofill the current password while merely viewing this page.
  // It is verification input, not a pending password change on its own.
  useSettingsDraft({ label: t('账号安全'), dirty: tab === 'security' && (!!pw.new || !!pw.again || !!code || ghDirty), busy: tab === 'security' && busy,
    discard: () => { setPw({ old: '', new: '', again: '' }); setCode(''); setGhForm({ id: null, secret: '' }) } })
  const go = (id: string) => { if (id !== tab) void navigate({ hash: '#' + id }, { replace: true }) }
  const settingsNav = useRef<HTMLElement>(null)
  const [moreTabs, setMoreTabs] = useState(false)
  const updateTabOverflow = () => { const nav = settingsNav.current; setMoreTabs(!!nav && nav.scrollLeft + nav.clientWidth < nav.scrollWidth - 2) }
  useEffect(() => {
    const nav = settingsNav.current
    if (!nav) return
    const observer = new ResizeObserver(updateTabOverflow)
    observer.observe(nav); updateTabOverflow()
    return () => observer.disconnect()
  }, [])
  useEffect(() => {
    const nav = settingsNav.current
    const active = nav?.querySelector<HTMLElement>('[aria-current="page"]')
    if (nav && active && nav.scrollWidth > nav.clientWidth) {
      nav.scrollTo({ left: nav.scrollLeft + active.getBoundingClientRect().left - nav.getBoundingClientRect().left - (nav.clientWidth - active.clientWidth) / 2 })
    }
    updateTabOverflow()
  }, [tab])

  return (
    <>
      <PageHeader title={t('设置')} sub={t('面板、证书、账号安全、备份与外观')} />
      <div className="settings">
        <div className="settings-nav-shell" data-more={moreTabs}>
        <nav ref={settingsNav} onScroll={updateTabOverflow} className="snav" aria-label={t('设置分区')}>
          {settingTabs.map((t) => <button key={t.id} type="button" className={'snav-item' + (tab === t.id ? ' on' : '')} aria-current={tab === t.id ? 'page' : undefined} title={t.hint} onClick={() => go(t.id)}>{t.icon}<span><b>{t.label}</b><small>{t.hint}</small></span></button>)}
        </nav>
        </div>
        <div className="spane" key={tab}>
        {tab === 'network' && <NetworkDatabaseSettings />}
        {tab === 'unlock' && <UnlockSettings />}
        {tab === 'game' && <GameSettings />}
        {tab === 'vpn' && <VPNCASettings />}
        {tab === 'notifications' && <><NotificationSettings /><ResourceAlertSettings /></>}
        {tab === 'general' && <>
        <Access />
        <section className="card" style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
          <h2>{t('常规')}</h2>
          <fieldset className="settings-fields" disabled={generalSaver.busy || s.loading || !generalBaseline}>
          <div className="form-grid">
            <Field label={t('站点标题')} full><GlassFieldInput value={f.site_title ?? ''} onChange={(e) => set('site_title', e.target.value)} /></Field>
            <Field label={t('订阅更新间隔（小时）')}><GlassFieldInput inputClassName="mono" value={f.sub_update_interval ?? ''} onChange={(e) => set('sub_update_interval', e.target.value)} /></Field>
            <Field label={t('每用户设备上限')} hint={t('WireGuard 与 OpenVPN 共用，含默认设备；0 或负数为不限。已登出的客户端设备不占名额')}><GlassFieldInput inputClassName="mono" value={f.ovpn_max_devices_per_user ?? ''} onChange={(e) => set('ovpn_max_devices_per_user', e.target.value)} /></Field>
            <DefaultVersion label={t('默认 Xray 版本')} type="xray" value={f.default_xray ?? ''} onChange={(v) => set('default_xray', v)} />
            <DefaultVersion label={t('默认 sing-box 版本')} type="singbox" value={f.default_singbox ?? ''} onChange={(v) => set('default_singbox', v)} />
            <DefaultVersion label={t('默认 strongSwan 版本')} type="strongswan" value={f.default_strongswan ?? ''} onChange={(v) => set('default_strongswan', v)} />
            <DefaultVersion label={t('默认 OpenVPN 版本')} type="openvpn" value={f.default_openvpn ?? ''} onChange={(v) => set('default_openvpn', v)} />
            <DefaultVersion label={t('默认 WireGuard 版本')} type="wireguard" value={f.default_wireguard ?? ''} onChange={(v) => set('default_wireguard', v)} />
          </div>
          <details className="settings-disclosure"><summary>{t('高级访问限制')}</summary><div className="form-grid">
            <Field label={t('IP 超限封禁（分钟）')} hint={t('0 为只告警不封禁')}><GlassFieldInput inputClassName="mono" value={f.ip_ban_minutes ?? ''} onChange={(e) => set('ip_ban_minutes', e.target.value)} /></Field>
            <Field label={t('IP 限制受信任地址')} full hint={t('每行一个 IP 或 CIDR，不计入用户的同时在线 IP 数（如家庭 / 公司出口、自己的中转节点）')}>
              <textarea className="input mono" style={{ minHeight: 56 }} value={f.ip_limit_trusted ?? ''} onChange={(e) => set('ip_limit_trusted', e.target.value)} placeholder={'203.0.113.10\n198.51.100.0/24'} />
            </Field>
          </div></details>
          <details className="settings-disclosure"><summary>{t('证书申请与验证')}</summary><div className="settings-fields">
          <b>ACME（Let's Encrypt）</b>
          <div className="hint" style={{ marginTop: -6 }}>{t('只填邮箱即可用 HTTP 验证签发（由域名指向的节点在 80 端口应答）；再填 Cloudflare Token 则改用 DNS 验证，支持泛域名、无需 80 端口。')}</div>
          <div className="form-grid">
            <Field label={t('邮箱')}><GlassFieldInput type="email" value={f.acme_email ?? ''} onChange={(e) => set('acme_email', e.target.value)} /></Field>
            <Field label="Cloudflare DNS Token" hint={s.data?.acme_cf_token_set ? t('已保存（留空不修改）') : t('可选 · 权限：Zone.Zone 读取 + Zone.DNS 编辑。用于 ACME 的 DNS 验证，也是「域名」页 Cloudflare DNS 服务商的默认 Token。CDN 用的 Token 权限更多，在「CDN 配置档」页单独填写')}>
              <GlassFieldInput inputClassName="mono" type="password" autoComplete="off" value={f.acme_cf_token ?? ''} onChange={(e) => set('acme_cf_token', e.target.value)} />
            </Field>
          </div>
          </div></details>
          <details className="settings-disclosure" id="shodan"><summary>{t('Shodan')}</summary><div className="form-grid">
            <Field label="Shodan API Key" full hint={s.data?.shodan_api_key_set ? t('已保存（留空不修改）') : t('可选 · 用于 REALITY 目标扫描的「从 Shodan 发现」和 CDN 配置档的「第三方反代 IP」。每页搜索结果消耗 1 个查询额度')}>
              <GlassFieldInput inputClassName="mono" type="password" autoComplete="off" value={f.shodan_api_key ?? ''} onChange={(e) => set('shodan_api_key', e.target.value)} />
            </Field>
          </div></details>
          <details className="settings-disclosure"><summary>{t('使用统计')}</summary><div className="form-grid">
            <label className="chk"><input type="checkbox" checked={f.usage_stats !== 'false'} onChange={(e) => set('usage_stats', e.target.checked ? 'true' : 'false')} />{t('参与使用统计')}</label>
            <div className="hint">{t('每 10 分钟向授权服务器发送一次匿名上报（实例 ID、面板版本、版本类型、集群机器数），用于统计在线实例数并在 README 和仪表盘展示；不含用户、节点或地址，上报来源 IP 仅记录在授权后台的实例明细中，不对外公开。关闭后不再上报。未配置授权服务器时不上报。')}</div>
          </div></details>
          <SettingsSaveBar loading={s.loading} dirty={generalDirty} busy={generalSaver.busy} error={generalSaver.error || s.error} disabled={s.loading || !s.data} onSave={saveGeneral} />
          </fieldset>
        </section>
        <UserNodesSettings />
        <details className="card settings-disclosure"><summary>{t('部署信息')}</summary><div className="settings-fields">
          <dl className="kv" style={{ margin: 0, gridTemplateColumns: '120px minmax(0,1fr)' }}>
            <dt>{t('版本')}</dt><dd className="mono">{s.data?.version}</dd>
            <dt>{t('后台路径')}</dt><dd className="mono">{s.data?.admin_path}</dd>
            <dt>{t('公开地址')}</dt><dd className="mono">{s.data?.public_url || t('未设置（POLARIS_PUBLIC_URL）')}</dd>
            <dt>{t('Agent 接入点')}</dt><dd className="mono">{s.data?.agent_url}</dd>
          </dl>
          <Field label={t('CA 指纹（SHA-256）')} hint={t('安装命令携带此指纹，Agent 首次接入时校验主控身份')}><CopyBox text={s.data?.ca_sha256 ?? ''} /></Field>
          <div className="note">{t('后台路径、域名、端口和公开地址可在上方「面板访问」修改；数据库与加密密钥通过 /etc/polaris/polaris.env 设置（见 README）。使用后台路径时，其他路径一律返回 404 或伪装站点。')}</div>
        </div></details>
        </>}
        {tab === 'update' && <><Updates /><ClientDistSettings /><Cluster /><OperationalHealth /></>}
        {tab === 'appearance' && <Appearance />}
        {tab === 'backup' && <Backups />}
        {tab === 'mail' && <MailSettings />}
        {tab === 'ai' && <AISettings />}
        {tab === 'security' && <>
 <AvatarSettings />
 <Passkeys />
        <section className="card" style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
          <h2>{t('修改密码')} · {me.data?.username}</h2>
          <Field label={t('原密码')}><GlassFieldInput type={showPw ? 'text' : 'password'} autoComplete="current-password" autoCapitalize="none" spellCheck={false} value={pw.old} onChange={(e) => setPw({ ...pw, old: e.target.value })} /></Field>
          <Field label={t('新密码')} hint={pw.new && pw.new.trim() !== pw.new ? t('首尾不能有空格') : t('至少 8 位')}><GlassFieldInput type={showPw ? 'text' : 'password'} autoComplete="new-password" autoCapitalize="none" spellCheck={false} value={pw.new} onChange={(e) => setPw({ ...pw, new: e.target.value })} /></Field>
          <Field label={t('确认新密码')} hint={pw.again && pw.again !== pw.new ? t('两次输入的新密码不一致') : undefined}><GlassFieldInput type={showPw ? 'text' : 'password'} autoComplete="new-password" autoCapitalize="none" spellCheck={false} value={pw.again} onChange={(e) => setPw({ ...pw, again: e.target.value })} /></Field>
          <label className="chk"><input type="checkbox" checked={showPw} onChange={(e) => setShowPw(e.target.checked)} />{t('显示密码')}</label>
          <div><GlassButton size="md" disabled={busy || !pw.old || pw.new.length < 8 || pw.new !== pw.again || pw.new.trim() !== pw.new} onClick={() => run(async () => { const r = await post<{ token: string }>('/auth/password', { old: pw.old, new: pw.new }); setToken(r.token); setPw({ old: '', new: '', again: '' }) }, t('密码已修改，下次请用新密码登录；其他设备上的登录已退出'))}>{t('修改密码')}</GlassButton></div>
        </section>
        <section className="card" style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
          <h2>{t('二次验证（TOTP）')}</h2>
          <div className="sub" style={{ margin: 0 }}>{t('当前：')}{me.data?.totpEnabled ? t('已开启') : t('未开启')}{me.data?.totpEnabled ? ' · ' + t('恢复码剩余 {n} 个', { n: me.data.recoveryCodesLeft ?? 0 }) : ''}</div>
          {codes && <RecoveryCodesModal codes={codes} onClose={() => setCodes(null)} />}
          {me.data?.totpEnabled && !totp && (me.data.recoveryCodesLeft ?? 0) < 4 && <div className="note warn">{t('恢复码快用完了，建议重新生成并保存。')}</div>}
          {!totp ? (
            <div className="row">
              <GlassButton size="md" disabled={busy} onClick={() => run(async () => setTotp(await post('/auth/totp/setup')))}>{me.data?.totpEnabled ? t('重新绑定') : t('开始绑定')}</GlassButton>
              {me.data?.totpEnabled && <GlassButton size="md" disabled={busy} onClick={() => run(async () => { setCodes((await post<{ recoveryCodes: string[] }>('/auth/totp/recovery-codes')).recoveryCodes); me.reload() })}>{t('重新生成恢复码')}</GlassButton>}
            </div>
          ) : (
            <>
              <QR text={totp.url} size={180} />
              <CopyBox text={totp.secret} />
              <Field label={t('验证码')}><GlassFieldInput inputClassName="mono" inputMode="numeric" autoComplete="one-time-code" maxLength={6} value={code} onChange={(e) => setCode(e.target.value)} /></Field>
              <div className="row">
                <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || code.length < 6} onClick={() => run(async () => { const r = await post<{ recoveryCodes: string[] }>('/auth/totp/enable', { code, enable: true }); setTotp(null); setCode(''); me.reload(); setCodes(r.recoveryCodes) }, t('二次验证已开启'))}>{t('开启')}</GlassButton>
              </div>
            </>
          )}
          <h2 style={{ marginTop: 8 }}><span className="row" style={{ gap: 8 }}><Icon.GitHub />{t('GitHub 登录')}</span></h2>
          {me.data?.githubLogin ? (
            <div className="row">
              <span className="small">{t('当前账号已绑定')} <b>@{me.data.githubLogin}</b>{t('，可在登录页用 GitHub 登录')}{me.data.totpEnabled ? t('（仍需二次验证码）') : ''}</span>
              <span className="spacer" />
              <GlassButton size="sm" danger disabled={busy} onClick={async () => {
                if (await confirm(t('解除 GitHub 绑定？之后只能用密码登录。'))) run(async () => { await post('/auth/github/unbind'); me.reload() }, t('已解除绑定'))
              }}>{t('解除绑定')}</GlassButton>
            </div>
          ) : gh.data?.enabled ? (
            <div className="row">
              <span className="small mute">{t('绑定后可在登录页一键用 GitHub 登录')}</span><span className="spacer" />
              <GlassButton size="sm" disabled={busy} onClick={() => run(async () => { location.href = (await post<{ url: string }>('/auth/github/bind-url')).url })}><Icon.GitHub />{t('绑定 GitHub')}</GlassButton>
            </div>
          ) : null}
          <details className="more" open={!gh.data?.enabled}>
            <summary>{t('OAuth App 设置')}{gh.data?.enabled ? t('（已配置）') : ''}</summary>
            <div style={{ display: 'grid', gap: 10, marginTop: 10 }}>
              <div className="hint">{t('在 GitHub → Settings → Developer settings → OAuth Apps 新建应用，「Authorization callback URL」填写下方地址，然后填入 Client ID 与 Client Secret。')}</div>
              <CopyBox text={gh.data?.callbackUrl ?? ''} />
              <div className="form-grid">
                <Field label="Client ID"><GlassFieldInput inputClassName="mono" autoComplete="off" disabled={busy || !gh.data} value={ghId} onChange={(e) => setGhForm({ ...ghForm, id: e.target.value.trim() })} /></Field>
                <Field label="Client Secret" hint={gh.data?.enabled ? t('已保存（留空不修改）') : undefined}><GlassFieldInput inputClassName="mono" type="password" autoComplete="new-password" disabled={busy || !gh.data} value={ghForm.secret} onChange={(e) => setGhForm({ ...ghForm, secret: e.target.value.trim() })} /></Field>
              </div>
              <div><GlassButton size="sm" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !gh.data || !ghId || !ghDirty} onClick={() => run(async () => {
                await put('/settings', ghForm.secret ? { github_client_id: ghId, github_client_secret: ghForm.secret } : { github_client_id: ghId })
                setGhSavedId(ghId); setGhForm({ id: null, secret: '' }); gh.reload()
              }, t('GitHub 登录配置已保存'))}>{t('保存')}</GlassButton></div>
            </div>
          </details>
          {me.data?.totpEnabled && !totp && (
            <div className="row" style={{ marginTop: 4 }}>
              <input className="input mono" style={{ width: 140 }} placeholder={t('验证码')} autoComplete="one-time-code" inputMode="numeric" maxLength={6} value={code} onChange={(e) => setCode(e.target.value)} />
              <GlassButton size="md" danger disabled={busy || code.length < 6} onClick={() => run(async () => { await post('/auth/totp/enable', { code, enable: false }); setCode(''); me.reload() }, t('已关闭'))}>{t('关闭二次验证')}</GlassButton>
            </div>
          )}
        </section>
        <AdminAccounts />
        <SSOProviders />
        <APITokens />
        <Sessions />
        <LoginProtection />
        </>}
        </div>
      </div>
    </>
  )
}
