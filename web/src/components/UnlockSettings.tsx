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
export function UnlockSettings() {
  const info = useLoad((signal) => get<Record<string, any>>('/settings', signal))
  const [form, setForm] = useState<{ enabled: boolean; pub: boolean; domains: string } | null>(null)
  const [baseline, setBaseline] = useState('')
  const saver = useSettingsSave()
  useEffect(() => {
    if (info.data) {
      const next = {
        enabled: (info.data.unlock_enabled ?? 'true') === 'true',
        pub: (info.data.unlock_public_enabled ?? 'false') === 'true',
        domains: info.data.unlock_custom_domains ?? '',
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
