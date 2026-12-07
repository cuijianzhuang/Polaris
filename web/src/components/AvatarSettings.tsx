import { useEffect, useState } from 'react'
import { get, put } from '../api'
import { t } from '../i18n'
import { Field, useLoad } from './ui'
import { useSettingsDraft, useSettingsSave } from './SettingsDrafts'
import Avatar from './Avatar'
import {GlassButton, GlassFieldInput} from './glass'

type Profile = { username: string; avatarEmail?: string; avatarURL?: string }

export default function AvatarSettings({ compact = false, onSaved }: { compact?: boolean; onSaved?: () => void }) {
  const data = useLoad((signal) => get<Profile>('/auth/me', signal))
  const [email, setEmail] = useState('')
  const [baseline, setBaseline] = useState<string | null>(null)
  const saver = useSettingsSave()
  // Enable editing only after hydration; later profile refreshes update the
  // preview without overwriting a draft typed after the previous save.
  useEffect(() => { if (data.data && baseline === null) { const value = data.data.avatarEmail || ''; setEmail(value); setBaseline(value) } }, [data.data, baseline])
  const dirty = baseline !== null && email !== baseline
  const invalid = !!email.trim() && !/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(email.trim())
  const save = () => saver.run(async () => {
    const profile = await put<{ avatarEmail: string; avatarURL: string }>('/auth/avatar', { email: email.trim() })
    setEmail(profile.avatarEmail); setBaseline(profile.avatarEmail)
    window.dispatchEvent(new Event('polaris-avatar-updated'))
    data.reload(); onSaved?.()
  })
  useSettingsDraft({ label: t('账号头像'), dirty: !compact && dirty, busy: saver.busy, invalid, save })
  return <section className={compact ? 'avatar-settings' : 'card avatar-settings'} aria-busy={(baseline === null && !data.error) || saver.busy}>
    {!compact && <h2>{t('账号头像')}</h2>}
    <div className="avatar-settings-preview"><Avatar src={data.data?.avatarURL} name={data.data?.username || '?'} size={48} /><p className="hint">{t('使用头像邮箱对应的 Gravatar；未设置时显示默认头像。')}</p></div>
    <Field label={t('头像邮箱')} htmlFor="profile-avatar-email" hint={t('此邮箱仅用于头像显示，不作为登录或找回密码的地址。')}>
      <GlassFieldInput id="profile-avatar-email" type="email" autoComplete="off" maxLength={254} placeholder="name@example.com" value={email} onChange={(event) => setEmail(event.target.value)} disabled={baseline === null || saver.busy} />
    </Field>
    {data.error && <p className="note bad" role="alert">{data.error}</p>}
    {saver.error && <p className="note bad" role="alert">{saver.error}</p>}
    <div><GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={baseline === null || !dirty || invalid || saver.busy} onClick={save}>{saver.busy ? t('保存中…') : t('保存头像设置')}</GlassButton></div>
  </section>
}
