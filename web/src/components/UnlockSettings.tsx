import { useEffect, useState } from 'react'
import { get, put } from '../api'
import { t } from '../i18n'
import { SettingsSaveBar, useSettingsDraft, useSettingsSave } from './SettingsDrafts'
import { Field, Switch, useLoad } from './ui'
import { GlassFieldInput } from './glass'

// Unlock service card (settings → unlock service): the master switch
// for the whole self-hosted DNS unlock feature, the public-service
// gate, and the custom domain additions. Per-node roles live on the
// node detail card; this is the deployment-wide control point.
const UNLOCK_SERVICES: { key: string; name: string }[] = [
  { key: 'netflix', name: 'Netflix' },
  { key: 'disney', name: 'Disney+' },
  { key: 'youtube', name: 'YouTube' },
  { key: 'tiktok', name: 'TikTok' },
  { key: 'chatgpt', name: 'ChatGPT' },
  { key: 'bilibili', name: 'Bilibili' },
  { key: 'hbo', name: 'HBO / Max' },
]

type UnlockForm = {
  enabled: boolean; pub: boolean; domains: string
  svcDomains: Record<string, string>
  templates: Record<string, string>
}

function parseMap(raw: unknown): Record<string, string[]> {
  try {
    const m = JSON.parse(String(raw ?? '{}'))
    return typeof m === 'object' && m !== null ? m : {}
  } catch { return {} }
}

export function UnlockSettings() {
  const info = useLoad((signal) => get<Record<string, any>>('/settings', signal))
  const [form, setForm] = useState<UnlockForm | null>(null)
  const [baseline, setBaseline] = useState('')
  const saver = useSettingsSave()
  useEffect(() => {
    if (info.data) {
      const effD = parseMap(info.data.unlock_domains_effective)
      const effT = parseMap(info.data.unlock_templates_effective)
      const next: UnlockForm = {
        enabled: (info.data.unlock_enabled ?? 'true') === 'true',
        pub: (info.data.unlock_public_enabled ?? 'false') === 'true',
        domains: info.data.unlock_custom_domains ?? '',
        svcDomains: Object.fromEntries(UNLOCK_SERVICES.map((sv) => [sv.key, (effD[sv.key] ?? []).join('\n')])),
        templates: Object.fromEntries(UNLOCK_SERVICES.map((sv) => [sv.key, (effT[sv.key] ?? []).join(', ')])),
      }
      setForm(next)
      setBaseline(JSON.stringify(next))
    }
  }, [info.data])
  const dirty = !!form && !!baseline && JSON.stringify(form) !== baseline
  const save = async () => {
    if (!dirty || !form) return true
    if (saver.busy || info.loading) return false
    return saver.run(async () => {
      await put('/settings', {
        unlock_enabled: String(form.enabled),
        unlock_public_enabled: String(form.pub),
        unlock_custom_domains: form.domains,
        unlock_service_domains: JSON.stringify(Object.fromEntries(UNLOCK_SERVICES.map((sv) => [
          sv.key,
          (form.svcDomains[sv.key] ?? '').split(/\n+/).map((x) => x.trim()).filter(Boolean),
        ]))),
        unlock_route_templates: JSON.stringify(Object.fromEntries(UNLOCK_SERVICES.map((sv) => [
          sv.key,
          (form.templates[sv.key] ?? '').split(/[,，\s]+/).map((x) => x.trim().toUpperCase()).filter(Boolean),
        ]))),
      })
      setBaseline(JSON.stringify(form))
      info.reload()
    })
  }
  useSettingsDraft({
    label: t('解锁服务'), dirty, busy: saver.busy, save,
    discard: () => { if (baseline) setForm(JSON.parse(baseline)) },
  })
  const v = form
  return (
    <section className="card ops-stack">
      <div className="ctitle"><h2>{t('解锁服务')}</h2></div>
      <div className="hint">{t('自建 DNS 解锁：把某些节点设为解锁后端，其他节点（或外部用户）经它解锁流媒体。后端与消费关系在各节点详情的「DNS 解锁」卡里配置。')}</div>
      {info.error && <div className="note warn" role="alert">{info.error}</div>}
      <fieldset className="settings-fields" disabled={saver.busy || info.loading || !v}>
        <Field label={t('解锁服务总开关')} hint={t('关闭后所有后端的解锁 DNS 与 SNI 出口立即停止下发，消费节点回落直连解析；节点上的角色配置保留，重新开启即恢复')}>
          <label className="row small">
            <Switch label={t('解锁服务总开关')} on={v?.enabled ?? true} onChange={(x) => v && setForm({ ...v, enabled: x })} />
            {v?.enabled ? t('已开启') : t('已关闭')}
          </label>
        </Field>
        <Field label={t('对外解锁服务')} hint={t('开放后，用户中心出现「解锁服务」：用户可授权自己的公网 IP，使用已开启对外服务的解锁后端（节点详情里逐个开启）')}>
          <label className="row small">
            <Switch label={t('对外解锁服务')} on={v?.pub ?? false} disabled={!v?.enabled} onChange={(x) => v && setForm({ ...v, pub: x })} />
            {t('开启')}
          </label>
        </Field>
        <Field label={t('解锁自定义域名')} hint={t('追加到内置解锁域名列表（每行一个域名，含子域名）')} htmlFor="unlock-domains">
          <GlassFieldInput id="unlock-domains" value={v?.domains ?? ''} disabled={!v?.enabled} onChange={(e) => v && setForm({ ...v, domains: e.target.value })} placeholder="example.com" />
        </Field>
        <div className="ctitle" style={{ marginTop: 8 }}><h3>{t('流媒体服务域名')}</h3></div>
        <div className="hint">{t('每个平台用于解锁分流的域名列表（每行一个，含子域名）。保存后替换该平台的内置列表；改动会立即下发到所有解锁后端与消费节点。')}</div>
        {UNLOCK_SERVICES.map((sv) => (
          <Field key={sv.key} label={sv.name} htmlFor={`unlock-svc-${sv.key}`}>
            <textarea id={`unlock-svc-${sv.key}`} className="input mono" rows={4} style={{ width: '100%', fontSize: 12 }}
              value={v?.svcDomains[sv.key] ?? ''} disabled={!v?.enabled}
              onChange={(e) => v && setForm({ ...v, svcDomains: { ...v.svcDomains, [sv.key]: e.target.value } })} />
          </Field>
        ))}
        <div className="ctitle" style={{ marginTop: 8 }}><h3>{t('分流模板（地区偏好）')}</h3></div>
        <div className="hint">{t('节点详情里「按地区自动匹配」模板使用的地区优先顺序（两位地区代码，逗号分隔，靠前优先）。')}</div>
        {UNLOCK_SERVICES.map((sv) => (
          <Field key={sv.key} label={sv.name} htmlFor={`unlock-tpl-${sv.key}`}>
            <GlassFieldInput id={`unlock-tpl-${sv.key}`} value={v?.templates[sv.key] ?? ''} disabled={!v?.enabled}
              onChange={(e) => v && setForm({ ...v, templates: { ...v.templates, [sv.key]: e.target.value } })} placeholder="SG, US, JP" />
          </Field>
        ))}
        <div>
          <button type="button" className="btn" disabled={!v || saver.busy} onClick={() => {
            if (!v || !info.data) return
            const bd = parseMap(info.data.unlock_domains_builtin)
            const bt = parseMap(info.data.unlock_templates_builtin)
            setForm({
              ...v,
              svcDomains: Object.fromEntries(UNLOCK_SERVICES.map((sv) => [sv.key, (bd[sv.key] ?? []).join('\n')])),
              templates: Object.fromEntries(UNLOCK_SERVICES.map((sv) => [sv.key, (bt[sv.key] ?? []).join(', ')])),
            })
          }}>{t('恢复内置域名与模板')}</button>
        </div>
      </fieldset>
      {info.data && (
        <p className="small mute">
          {t('当前状态')}：{info.data.unlock_backends ?? 0} {t('个解锁后端')} · {info.data.unlock_consumers ?? 0} {t('个消费节点')} · {info.data.unlock_clients ?? 0} {t('个对外授权用户')}
        </p>
      )}
      <SettingsSaveBar loading={info.loading} dirty={dirty} busy={saver.busy} error={saver.error || info.error} disabled={info.loading || !info.data} onSave={save} />
    </section>
  )
}
