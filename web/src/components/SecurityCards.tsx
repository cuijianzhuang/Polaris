import { useEffect, useState } from 'react'
import {GlassButton, GlassFieldInput, GlassSelectField} from './glass'
import { SettingsSaveBar, useSettingsDraft, useSettingsSave } from './SettingsDrafts'
import { del, get, post, put } from '../api'
import { ago } from '../format'
import { copyText, Field, Modal, Switch, useAction, useConfirm, useLoad } from './ui'
import { t } from '../i18n'

// RecoveryCodesModal shows freshly issued recovery codes once.
export function RecoveryCodesModal({ codes, onClose }: { codes: string[]; onClose: () => void }) {
  const text = codes.join('\n')
  const save = () => {
    const a = document.createElement('a')
    a.href = URL.createObjectURL(new Blob([`${t('Polaris 二次验证恢复码（每个只能用一次）')}\n${location.host}\n\n${text}\n`], { type: 'text/plain' }))
    a.download = 'polaris-recovery-codes.txt'
    a.click()
  }
  return (
    <Modal title={t('保存恢复码')} onClose={onClose} footer={<>
      <GlassButton size="md" onClick={() => copyText(text)}>{t('复制')}</GlassButton>
      <GlassButton size="md" onClick={save}>{t('下载')}</GlassButton>
      <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} onClick={onClose}>{t('我已保存')}</GlassButton>
    </>}>
      <div className="sub" style={{ margin: 0 }}>{t('手机丢失或验证器被删除时，可以用恢复码代替验证码登录。每个只能用一次，')}<b>{t('只显示这一次')}</b>{t('，请保存在密码管理器或离线处。')}</div>
      <div className="mono" style={{ display: 'grid', gridTemplateColumns: 'repeat(2, minmax(0, 1fr))', gap: 8, marginTop: 12, fontSize: 15 }}>
        {codes.map((c) => <div key={c} style={{ background: 'var(--bg-2, var(--bg))', borderRadius: 8, padding: '8px 10px', textAlign: 'center' }}>{c}</div>)}
      </div>
    </Modal>
  )
}

type Session = { id: string; username: string; via: string; ip: string; device: string; lastSeen: string; createdAt: string; current: boolean }
const viaLabel: Record<string, string> = { password: t('密码'), github: 'GitHub', telegram: 'Telegram' }

// Sessions lists signed-in browsers; any can be ended.
export function Sessions() {
  const list = useLoad((signal) => get<Session[]>('/auth/sessions', signal))
  const { busy, run } = useAction()
  const confirm = useConfirm()
  const ss = list.data ?? []
  return (
    <section className="card" style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
      <div className="ctitle"><span>{t('登录中的设备')}</span>
        {ss.length > 1 && <GlassButton size="sm" danger disabled={busy} onClick={async () => {
          if (await confirm(t('结束除当前设备外的所有登录？'), { danger: true, ok: t('全部结束') })) run(async () => { await post('/auth/sessions/revoke-others'); list.reload() }, t('已结束其他登录'))
        }}>{t('结束其他所有登录')}</GlassButton>}
      </div>
      <div className="sub" style={{ margin: 0 }}>{t('每次登录都是一个会话；看到不认识的设备或地址，立即结束它并修改密码。')}</div>
      <div style={{ display: 'grid', gap: 8 }}>
        {ss.map((s) => (
          <div key={s.id} className="row" style={{ flexWrap: 'nowrap', gap: 10, borderTop: '1px solid var(--line)', paddingTop: 8 }}>
            <div style={{ flex: 1, minWidth: 0 }}>
              <div style={{ fontWeight: 500 }}>{s.device || t('未知设备')}{s.current && <span className="tag ok" style={{ marginLeft: 6 }}>{t('当前')}</span>}</div>
              <div className="hint mono">{s.username} · {viaLabel[s.via] ?? s.via} · {s.ip} · {t('活动于 {ago}', { ago: ago(s.lastSeen) })}</div>
            </div>
            {!s.current && <GlassButton size="sm" disabled={busy} onClick={() => run(async () => { await del('/auth/sessions/' + s.id); list.reload() }, t('已结束'))}>{t('结束')}</GlassButton>}
          </div>
        ))}
      </div>
    </section>
  )
}

type Ban = { ip: string; failures: number; bans: number; until?: string; reason: string; updatedAt: string }
type Info = { bans: Ban[]; allowlist: string; banFailures: number; trustedProxies: string[]; yourIp: string }

// LoginProtection: per-IP bans, the allowlist and proxy trust.
export function LoginProtection() {
  const info = useLoad((signal) => get<Info>('/security', signal))
  const [f, setF] = useState({ allow: '', fails: '' })
  const { busy, run } = useAction()
  const saver = useSettingsSave()
  const [baseline, setBaseline] = useState('')
  const d = info.data
  useEffect(() => { if (d) { const next = { allow: d.allowlist, fails: String(d.banFailures) }; setF(next); setBaseline(JSON.stringify(next)) } }, [d])
  const dirty = !!baseline && JSON.stringify(f) !== baseline
  const save = async () => {
    if (!dirty) return true
    if (busy || saver.busy || info.loading) return false
    return saver.run(async () => { await put('/settings', { login_allowlist: f.allow.trim(), login_ban_failures: f.fails || '10' }); setBaseline(JSON.stringify(f)); info.reload() })
  }
  useSettingsDraft({ label: t('登录防护'), dirty, busy: busy || saver.busy, save, discard: () => setF(JSON.parse(baseline || '{"allow":"","fails":""}')) })
  const banned = (d?.bans ?? []).filter((b) => b.until && new Date(b.until) > new Date())
  return (
    <section className="card" style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
      <h2>{t('登录防护')}</h2>
      <div className="sub" style={{ margin: 0 }}>{t('同一 IP 15 分钟内登录失败达到次数即封禁，首次 15 分钟，之后每次翻倍（最长 7 天），重启不会清除；账号本身失败 5 次锁定 15 分钟。白名单内的地址永不封禁。')}</div>
      <div className="form-grid">
        <Field label={t('封禁阈值（次）')}><GlassFieldInput inputClassName="mono" disabled={saver.busy || info.loading || !baseline} inputMode="numeric" value={f.fails} onChange={(e) => setF({ ...f, fails: e.target.value.replace(/\D/g, '') })} /></Field>
        <Field label={t('登录白名单')} hint={t('IP 或网段，逗号 / 换行分隔。你现在的地址：{ip}', { ip: d?.yourIp ?? '…' })}>
          <textarea disabled={saver.busy || info.loading || !baseline} className="input mono" style={{ minHeight: 60 }} value={f.allow} placeholder={d?.yourIp} onChange={(e) => setF({ ...f, allow: e.target.value })} />
        </Field>
      </div>
      <SettingsSaveBar loading={info.loading} dirty={dirty} busy={saver.busy} error={saver.error || info.error} disabled={busy || info.loading || !d} onSave={save} />
      <div className="hint">{t('真实访客 IP：只信任来自 {proxies} 的反向代理转发的 X-Forwarded-For；放在其他代理或 CDN 后面时，在 polaris.env 设置 POLARIS_TRUSTED_PROXIES。', { proxies: d?.trustedProxies.length ? d.trustedProxies.join(t('、')) : t('本机与内网地址') })}</div>
      {banned.length > 0 && <>
        <h2 style={{ fontSize: 14 }}>{t('已封禁（{n}）', { n: banned.length })}</h2>
        {banned.map((b) => (
          <div key={b.ip} className="row" style={{ flexWrap: 'nowrap', gap: 10 }}>
            <div style={{ flex: 1, minWidth: 0 }}>
              <div className="mono" style={{ fontWeight: 500 }}>{b.ip}</div>
              <div className="hint">{b.reason} · {t('第 {n} 次', { n: b.bans })} · {t('至 {time}', { time: new Date(b.until!).toLocaleString() })}</div>
            </div>
            <GlassButton size="sm" disabled={busy} onClick={() => run(async () => { await del('/security/bans/' + encodeURIComponent(b.ip)); info.reload() }, t('已解封'))}>{t('解封')}</GlassButton>
          </div>
        ))}
      </>}
    </section>
  )
}

type Provider = { id: string; name: string; kind: 'oidc' | 'oauth2'; issuer: string; authUrl: string; tokenUrl: string; userInfoUrl: string
  clientId: string; scopes: string; subjectField: string; loginField: string; enabled: boolean }
type ProviderForm = Partial<Provider> & { clientSecret?: string }

// Compare only editable values. Empty optional fields and response metadata
// must not manufacture a draft, nor may a later list refresh change its baseline.
function providerDraftValue(form: ProviderForm) {
  const fields = ['name', 'issuer', 'authUrl', 'tokenUrl', 'userInfoUrl', 'clientId', 'clientSecret', 'scopes', 'subjectField', 'loginField'] as const
  return JSON.stringify([form.kind ?? 'oidc', form.enabled !== false, ...fields.map((key) => form[key] ?? '')])
}

// Presets fill the usual endpoints; the tenant / realm parts are placeholders to edit.
const ssoPresets: { label: string; f: ProviderForm }[] = [
  { label: 'Google', f: { name: 'Google', kind: 'oidc', issuer: 'https://accounts.google.com' } },
  { label: 'Microsoft', f: { name: 'Microsoft', kind: 'oidc', issuer: `https://login.microsoftonline.com/${t('<租户 ID>')}/v2.0` } },
  { label: 'GitLab', f: { name: 'GitLab', kind: 'oidc', issuer: 'https://gitlab.com', scopes: 'openid profile email', loginField: 'nickname' } },
  { label: 'Keycloak', f: { name: 'Keycloak', kind: 'oidc', issuer: `https://${t('<keycloak 主机>')}/realms/<realm>` } },
  { label: 'Authentik', f: { name: 'Authentik', kind: 'oidc', issuer: `https://${t('<authentik 主机>')}/application/o/${t('<应用 slug>')}` } },
  { label: 'Okta', f: { name: 'Okta', kind: 'oidc', issuer: `https://${t('<你的域>')}.okta.com` } },
  { label: 'Auth0', f: { name: 'Auth0', kind: 'oidc', issuer: `https://${t('<你的租户>')}.auth0.com` } },
  { label: 'GitHub', f: { name: 'GitHub', kind: 'oauth2', authUrl: 'https://github.com/login/oauth/authorize', tokenUrl: 'https://github.com/login/oauth/access_token', userInfoUrl: 'https://api.github.com/user', scopes: 'read:user', subjectField: 'id', loginField: 'login' } },
  { label: t('其他 OIDC'), f: { name: '', kind: 'oidc' } },
  { label: t('其他 OAuth 2.0'), f: { name: '', kind: 'oauth2', subjectField: 'id', loginField: 'login' } },
]

// SSOProviders: single sign-on buttons for the login page, and this admin's
// bindings to them.
export function SSOProviders() {
  const list = useLoad((signal) => get<{ providers: Provider[]; callbackUrl: string }>('/sso/providers', signal))
  const mine = useLoad((signal) => get<{ providerId: string; login: string }[]>('/auth/sso/bindings', signal))
  const settings = useLoad((signal) => get<Record<string, any>>('/settings', signal))
  const [ssoUser, setSsoUser] = useState<boolean | null>(null)
  useEffect(() => { if (settings.data) setSsoUser(settings.data.sso_user_login === 'true') }, [settings.data])
  const [edit, setEdit] = useState<ProviderForm | null>(null)
  const [editBaseline, setEditBaseline] = useState('')
  const openEditor = (form: ProviderForm) => { setEdit(form); setEditBaseline(providerDraftValue(form)) }
  const { busy, run } = useAction()
  const confirm = useConfirm()
  useSettingsDraft({ label: t('单点登录'), dirty: !!edit && providerDraftValue(edit) !== editBaseline, busy, discard: () => setEdit(null) })
  const ps = list.data?.providers ?? []
  const bound = (id: string) => (mine.data ?? []).find((b) => b.providerId === id)
  const set = (k: keyof ProviderForm, v: string | boolean) => setEdit((x) => ({ ...x, [k]: v }))
  const save = () => run(async () => {
    if (edit?.id) await put('/sso/providers/' + edit.id, edit); else await post('/sso/providers', edit)
    setEdit(null); list.reload()
  }, t('已保存'))
  return (
    <section className="card" style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
      <div className="ctitle"><span>{t('单点登录')}</span><GlassButton size="sm" onClick={() => openEditor({ kind: 'oidc', name: '' })}>{t('+ 添加登录方式')}</GlassButton></div>
      <div className="sub" style={{ margin: 0 }}>{t('为登录页添加「使用 … 登录」：任意 OpenID Connect 提供方（Google、Microsoft、GitLab、Keycloak、Authentik、Okta、Auth0…）或 OAuth 2.0 服务。添加后点「绑定」把你的外部账号关联到当前管理员；开启了二次验证时仍需输入验证码。')}</div>
      <div className="toggle"><span>{t('允许注册用户使用已启用的单点登录提供方登录用户中心与面板（用户需先绑定，或以已验证邮箱自动注册）')}</span><Switch label={t('注册用户单点登录')} on={!!ssoUser} onChange={(v) => { setSsoUser(v); run(async () => { await put('/settings', { sso_user_login: String(v) }); settings.reload() }) }} /></div>
      {ps.length === 0 && <div className="hint">{t('还没有添加单点登录。')}</div>}
      {ps.map((p) => {
        const b = bound(p.id)
        return (
          <div key={p.id} className="row" style={{ flexWrap: 'nowrap', gap: 10, borderTop: '1px solid var(--line)', paddingTop: 8 }}>
            <div style={{ flex: 1, minWidth: 0 }}>
              <div style={{ fontWeight: 500 }}>{p.name} <span className="tag">{p.kind === 'oidc' ? 'OIDC' : 'OAuth 2.0'}</span>{!p.enabled && <span className="tag warn" style={{ marginLeft: 4 }}>{t('已停用')}</span>}</div>
              <div className="hint">{b ? t('已绑定：{login}', { login: b.login }) : t('当前管理员未绑定')} · {p.issuer || p.authUrl}</div>
            </div>
            {b ? <GlassButton size="sm" disabled={busy} onClick={async () => { if (await confirm(t('解除与 {name} 的绑定？之后不能再用它登录这个账号。', { name: p.name }), { danger: true, ok: t('解绑') })) run(async () => { await del('/auth/sso/bindings/' + p.id); mine.reload() }, t('已解除绑定')) }}>{t('解绑')}</GlassButton>
              : <GlassButton size="sm" disabled={busy || !p.enabled} onClick={() => run(async () => { location.href = (await post<{ url: string }>(`/auth/sso/${p.id}/bind-url`)).url })}>{t('绑定')}</GlassButton>}
            <GlassButton size="sm" onClick={() => openEditor({ ...p })}>{t('编辑')}</GlassButton>
            <GlassButton size="sm" danger onClick={async () => { if (await confirm(t('删除登录方式 {name}？已绑定的账号一并解除。', { name: p.name }), { danger: true })) run(async () => { await del('/sso/providers/' + p.id); list.reload(); mine.reload() }) }}>{t('删除')}</GlassButton>
          </div>
        )
      })}
      {edit && (
        <Modal title={edit.id ? t('编辑 {name}', { name: edit.name }) : t('添加登录方式')} wide onClose={() => setEdit(null)} footer={<>
          <GlassButton size="md" onClick={() => setEdit(null)}>{t('取消')}</GlassButton>
          <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !edit.name || !edit.clientId} onClick={save}>{t('保存')}</GlassButton>
        </>}>
          <div style={{ display: 'grid', gap: 12 }}>
            {!edit.id && <div className="chips">{ssoPresets.map((pr) => <button key={pr.label} type="button" className="chip sm" onClick={() => setEdit({ ...pr.f })}>{pr.label}</button>)}</div>}
            <div className="hint">{t('在提供方创建应用，回调地址（Redirect URI）填：')}</div>
            <CopyBoxInline text={list.data?.callbackUrl ?? ''} />
            <div className="form-grid">
              <Field label={t('按钮名称')}><GlassFieldInput value={edit.name ?? ''} onChange={(e) => set('name', e.target.value)} placeholder={t('公司 SSO')} /></Field>
              <Field label={t('类型')}>
                <GlassSelectField value={edit.kind} onChange={(e) => set('kind', e.target.value)}><option value="oidc">{t('OpenID Connect（自动发现）')}</option><option value="oauth2">{t('OAuth 2.0（手动填写地址）')}</option></GlassSelectField>
              </Field>
              {edit.kind === 'oidc'
                ? <Field label="Issuer" hint={t('会自动读取 /.well-known/openid-configuration')}><GlassFieldInput inputClassName="mono" value={edit.issuer ?? ''} onChange={(e) => set('issuer', e.target.value.trim())} /></Field>
                : <>
                  <Field label={t('授权地址')}><GlassFieldInput inputClassName="mono" value={edit.authUrl ?? ''} onChange={(e) => set('authUrl', e.target.value.trim())} /></Field>
                  <Field label={t('令牌地址')}><GlassFieldInput inputClassName="mono" value={edit.tokenUrl ?? ''} onChange={(e) => set('tokenUrl', e.target.value.trim())} /></Field>
                  <Field label={t('用户信息地址')}><GlassFieldInput inputClassName="mono" value={edit.userInfoUrl ?? ''} onChange={(e) => set('userInfoUrl', e.target.value.trim())} /></Field>
                </>}
              <Field label="Client ID"><GlassFieldInput inputClassName="mono" value={edit.clientId ?? ''} onChange={(e) => set('clientId', e.target.value.trim())} /></Field>
              <Field label="Client Secret" hint={edit.id ? t('留空不修改') : undefined}><GlassFieldInput inputClassName="mono" type="password" autoComplete="new-password" value={edit.clientSecret ?? ''} onChange={(e) => set('clientSecret', e.target.value.trim())} /></Field>
              <Field label="Scope" hint={edit.kind === 'oidc' ? t('默认 openid profile email') : t('按提供方要求填写')}><GlassFieldInput inputClassName="mono" value={edit.scopes ?? ''} onChange={(e) => set('scopes', e.target.value)} /></Field>
              <Field label={t('账号标识字段')} hint={edit.kind === 'oidc' ? t('默认 sub') : t('用户信息里唯一不变的字段，如 id')}><GlassFieldInput inputClassName="mono" value={edit.subjectField ?? ''} onChange={(e) => set('subjectField', e.target.value.trim())} /></Field>
              <Field label={t('显示名字段')} hint={t('如 preferred_username / email / login')}><GlassFieldInput inputClassName="mono" value={edit.loginField ?? ''} onChange={(e) => set('loginField', e.target.value.trim())} /></Field>
            </div>
            {edit.id && <label className="chk"><input type="checkbox" checked={edit.enabled ?? true} onChange={(e) => set('enabled', e.target.checked)} />{t('在登录页显示')}</label>}
          </div>
        </Modal>
      )}
    </section>
  )
}

function CopyBoxInline({ text }: { text: string }) {
  return <div className="row" style={{ flexWrap: 'nowrap' }}><code style={{ flex: 1, wordBreak: 'break-all' }}>{text}</code><GlassButton size="sm" onClick={() => copyText(text)}>{t('复制')}</GlassButton></div>
}

type APIToken = { id: string; name: string; pluginId?: string; prefix: string; scopes: string[]; createdBy: string; createdAt: string; lastUsedAt?: string; lastIp?: string; expiresAt?: string }
export const scopeLabel = (): Record<string, string> => ({
  'users:read': t('查看用户（含代理凭据）'), 'users:write': t('管理用户（创建、修改、续费、加流量）'), 'nodes:read': t('查看节点和入站'),
  'users:renew': t('仅续期用户'), 'users:traffic:add': t('仅增加用户流量'), 'subs:read': t('读取订阅链接与诊断'),
  'traffic:read': t('查看流量统计'), 'settings:read': t('查看设置'), 'nodes:metrics:write': t('上报节点外部指标（不能修改节点）'), 'cdn:ips:write': t('上报 CDN 优选 IP（测速点使用，不能修改配置档）'), 'metrics:read': t('读取监控指标（Prometheus 抓取 /metrics）'), 'redeem:write': t('生成和作废兑换码，读取套餐和流量包（发卡系统使用）'), 'mcp:full': t('MCP 智能体全功能（等同管理员操作面板全部业务功能，不含令牌/管理员/密码管理）'),
})

// APITokens: tokens for scripts and plugins to call the API without logging in.
export function APITokens() {
  const list = useLoad((signal) => get<{ tokens: APIToken[]; scopes: string[] }>('/tokens', signal))
  const [form, setForm] = useState<{ name: string; scopes: string[]; days: number } | null>(null)
  const [secret, setSecret] = useState('')
  const { busy, run } = useAction()
  const confirm = useConfirm()
  const ts = list.data?.tokens ?? []
  const labels = scopeLabel()
  const toggle = (sc: string) => setForm((f) => f && ({ ...f, scopes: f.scopes.includes(sc) ? f.scopes.filter((x) => x !== sc) : [...f.scopes, sc] }))
  return (
    <section className="card" style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
      <div className="ctitle"><span>{t('API 令牌')}</span><GlassButton size="sm" onClick={() => setForm({ name: '', scopes: ['users:read'], days: 0 })}>{t('+ 新建令牌')}</GlassButton></div>
      <div className="sub" style={{ margin: 0 }}>{t('给脚本和插件调用接口用，请求头带 Authorization: Bearer plt_…。令牌只能访问勾选的权限范围，不能修改设置或管理员。')}</div>
      {ts.length === 0 && <div className="hint">{t('还没有 API 令牌。')}</div>}
      {ts.map((tk) => (
        <div key={tk.id} className="row" style={{ flexWrap: 'nowrap', gap: 10, borderTop: '1px solid var(--line)', paddingTop: 8 }}>
          <div style={{ flex: 1, minWidth: 0 }}>
            <div style={{ fontWeight: 500 }}>{tk.name} <span className="mono small mute">{tk.prefix}…</span>{tk.pluginId && <span className="tag" style={{ marginLeft: 4 }}>{t('插件')}</span>}
              {tk.expiresAt && new Date(tk.expiresAt) < new Date() && <span className="tag bad" style={{ marginLeft: 4 }}>{t('已过期')}</span>}</div>
            <div className="hint">{tk.scopes.length ? tk.scopes.map((s) => labels[s] ?? s).join('、') : t('仅能读取令牌自身信息')}</div>
            <div className="hint">{tk.lastUsedAt ? t('最近使用 {when}', { when: ago(tk.lastUsedAt) }) + (tk.lastIp ? ' · ' + tk.lastIp : '') : t('从未使用')}{' · '}{tk.expiresAt ? t('{date} 到期', { date: tk.expiresAt.slice(0, 10) }) : t('永久有效')}</div>
          </div>
          <GlassButton size="sm" danger disabled={busy} onClick={async () => {
            if (await confirm(t('吊销令牌 {name}？使用它的脚本或插件会立即失去访问权限。', { name: tk.name }), { danger: true, ok: t('吊销') })) run(async () => { await del('/tokens/' + tk.id); list.reload() }, t('已吊销'))
          }}>{t('吊销')}</GlassButton>
        </div>
      ))}
      {form && (
        <Modal title={t('新建 API 令牌')} onClose={() => setForm(null)} footer={<>
          <GlassButton size="md" onClick={() => setForm(null)}>{t('取消')}</GlassButton>
          <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !form.name.trim()} onClick={() => run(async () => {
            const r = await post<{ secret: string }>('/tokens', { ...form, name: form.name.trim() })
            setForm(null); setSecret(r.secret); list.reload()
          })}>{t('创建')}</GlassButton>
        </>}>
          <div style={{ display: 'grid', gap: 12 }}>
            <Field label={t('名称')}><GlassFieldInput value={form.name} maxLength={64} placeholder={t('例如：发卡网对接')} onChange={(e) => setForm({ ...form, name: e.target.value })} /></Field>
            <Field label={t('权限范围')}>
              <div style={{ display: 'grid', gap: 6 }}>
                {(list.data?.scopes ?? Object.keys(labels)).map((sc) => <label key={sc} className="chk"><input type="checkbox" checked={form.scopes.includes(sc)} onChange={() => toggle(sc)} />{labels[sc] ?? sc} <span className="mono small mute">{sc}</span></label>)}
              </div>
            </Field>
            <Field label={t('有效期')}>
              <GlassSelectField value={form.days} onChange={(e) => setForm({ ...form, days: Number(e.target.value) })}>
                <option value={0}>{t('永久')}</option><option value={30}>{t('30 天')}</option><option value={90}>{t('90 天')}</option><option value={365}>{t('1 年')}</option>
              </GlassSelectField>
            </Field>
          </div>
        </Modal>
      )}
      {secret && (
        <Modal title={t('令牌已创建')} onClose={() => setSecret('')} footer={<GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} onClick={() => setSecret('')}>{t('我已保存')}</GlassButton>}>
          <div className="sub" style={{ margin: '0 0 10px' }}>{t('令牌')}<b>{t('只显示这一次')}</b>{t('，请立即复制保存。丢失后只能吊销重建。')}</div>
          <CopyBoxInline text={secret} />
        </Modal>
      )}
    </section>
  )
}
