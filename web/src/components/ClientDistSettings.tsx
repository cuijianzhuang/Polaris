import { useEffect, useState } from 'react'
import { get, post, put } from '../api'
import { t } from '../i18n'
import { datetime } from '../format'
import { SettingsSaveBar, useSettingsDraft, useSettingsSave } from './SettingsDrafts'
import { Field, Switch, useLoad, useToast } from './ui'
import { GlassButton, GlassFieldInput } from './glass'

// Client distribution (settings → version & updates): the panel
// mirrors the newest polaris-client release from a GitHub repo into
// its data directory, verifies every asset against the release's
// sha256sums.txt, and serves it on the portal download page and the
// device-token update feed. The token is a secret setting: it is
// only ever written, never read back (the form shows whether one is
// set). Sync runs from the button below or the daily job.

type ClientAsset = { name: string; os: string; arch: string; size: number; sha256: string }
type ClientDistStatus = {
  enabled: boolean; repo: string; tokenSet: boolean
  current: { version: string; publishedAt: string; syncedAt: string; assets: ClientAsset[] } | null
  lastSyncAt: string; lastError: string
}
type Form = { enabled: boolean; repo: string; token: string }

export function ClientDistSettings() {
  const settings = useLoad((signal) => get<Record<string, any>>('/settings', signal))
  const status = useLoad((signal) => get<ClientDistStatus>('/settings/client-dist', signal))
  const [form, setForm] = useState<Form | null>(null)
  const [baseline, setBaseline] = useState('')
  const [syncing, setSyncing] = useState(false)
  const saver = useSettingsSave()
  const toast = useToast()
  useEffect(() => {
    if (settings.data) {
      const next: Form = {
        enabled: (settings.data.client_dist_enabled ?? 'false') === 'true',
        repo: settings.data.client_dist_repo ?? 'cuijianzhuang/polaris-client',
        token: '',
      }
      setForm(next)
      setBaseline(JSON.stringify(next))
    }
  }, [settings.data])
  const dirty = !!form && JSON.stringify(form) !== baseline
  const save = async () => {
    if (!dirty || !form) return true
    if (saver.busy || settings.loading) return false
    return saver.run(async () => {
      const body: Record<string, string> = {
        client_dist_enabled: form.enabled ? 'true' : 'false',
        client_dist_repo: form.repo.trim(),
      }
      if (form.token) body.client_dist_token = form.token
      await put('/settings', body)
      settings.reload(); status.reload()
    })
  }
  useSettingsDraft({
    label: t('客户端分发'), dirty, busy: saver.busy, save,
    discard: () => { if (baseline) setForm(JSON.parse(baseline)) },
  })
  const syncNow = async () => {
    setSyncing(true)
    try {
      await post('/settings/client-dist/sync')
      toast(t('客户端已同步'))
      status.reload()
    } catch (e) { toast(e instanceof Error ? e.message : String(e), true); status.reload() } finally { setSyncing(false) }
  }
  const st = status.data
  return (
    <section className="card" style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
      <h2>{t('客户端分发')}</h2>
      <Field label={t('分发开关')} full hint={t('把自研客户端（polaris-client）的最新 GitHub Release 同步到面板本地：用户在用户中心「客户端下载」页从面板直接下载，客户端经设备令牌更新 feed 检查新版。同步时每个资产都按 Release 的 sha256sums.txt 校验，不符的丢弃并记审计；同步失败保留上一版。')}>
        <div className="switchrow">
          <Switch on={form?.enabled ?? false} onChange={(v) => form && setForm({ ...form, enabled: v })} label={t('启用客户端分发')} disabled={!form} />
        </div>
      </Field>
      <Field label={t('GitHub 仓库')} full hint={t('客户端 Release 所在仓库，owner/repo 形式。私有仓库必须填下面的 Token 才能拉取资产。')}>
        <GlassFieldInput value={form?.repo ?? ''} disabled={!form} placeholder="cuijianzhuang/polaris-client"
          onChange={(e) => form && setForm({ ...form, repo: e.target.value })} />
      </Field>
      <Field label="GitHub Token" full hint={t('只写不回显：留空表示不修改。建议用只读该仓库内容的细粒度 Token。')}>
        <GlassFieldInput type="password" autoComplete="new-password" value={form?.token ?? ''} disabled={!form}
          placeholder={settings.data?.client_dist_token_set ? t('已设置（留空不修改）') : t('未设置')}
          onChange={(e) => form && setForm({ ...form, token: e.target.value })} />
      </Field>
      <Field label={t('同步状态')} full hint={t('手动点「立即同步」或每天自动同步一次；同步只在全部资产校验通过后切换当前版本。')}>
        {status.error ? (
          <div className="note bad" role="alert">{t('同步状态加载失败，请重试')} <button className="link" type="button" disabled={status.loading} onClick={status.reload}>{t('重试')}</button></div>
        ) : !st ? (
          <div className="kv" aria-busy="true"><dt>{t('当前版本')}</dt><dd><span className="skeleton" style={{ width: 160 }} /></dd></div>
        ) : (
          <div style={{ display: 'grid', gap: 10 }}>
            <dl className="kv">
              <dt>{t('当前版本')}</dt><dd>{st.current ? <><code>{st.current.version}</code> · {t('发布于')} {datetime(st.current.publishedAt)} · {st.current.assets.length} {t('个资产')}</> : t('尚未同步')}</dd>
              <dt>{t('上次同步')}</dt><dd>{st.lastSyncAt ? datetime(st.lastSyncAt) : '—'}</dd>
            </dl>
            {st.lastError && <div className="note bad" role="alert">{t('上次同步失败（仍在提供上一版）')}：{st.lastError}</div>}
            <div><GlassButton size="sm" disabled={syncing || !st.enabled} onClick={syncNow}>{syncing ? <><span className="spinner" />{t('同步中…')}</> : t('立即同步')}</GlassButton>
              {!st.enabled && <span className="hint" style={{ marginLeft: 8 }}>{t('先开启上方开关并保存')}</span>}</div>
          </div>
        )}
      </Field>
      <SettingsSaveBar dirty={dirty} busy={saver.busy} loading={settings.loading} error={saver.error} onSave={save} />
    </section>
  )
}
