import { useState } from 'react'
import { del, get, post, put } from '../api'
import { t } from '../i18n'
import { GlassButton, GlassFieldInput, GlassSelectField } from './glass'
import { Empty, Field, Switch, useAction, useConfirm, useLoad, useToast } from './ui'

// Dedicated-line entry access control (design
// docs/design/line-node-access.md, batch 3): the card for one node's
// line provider config. The provider state (province mode / IP
// whitelist) is fetched live by the panel on every view; this card
// never edits a local copy of it, only sends the provider's own
// actions (set province, add/remove whitelist entries).

type LineState = {
  mode: string; province: string
  provinces: { value: string; label: string }[]
  whitelist: string[]; count: number; limit: number; allowedPrefixes: number[]
}
type LineView = {
  configured: boolean; apiUrl?: string; hasKey?: boolean; enabled?: boolean
  state?: LineState; stateError?: string
}

export function NodeLineAccessCard({ node }: { node: { id: string; name: string } }) {
  const view = useLoad((signal) => get<LineView>(`/nodes/${node.id}/line-access`, signal), [node.id])
  const act = useAction()
  const confirm = useConfirm()
  const toast = useToast()
  const [form, setForm] = useState<{ url: string; key: string } | null>(null)
  const [tab, setTab] = useState<'province' | 'ip' | null>(null)
  const [prov, setProv] = useState<string | null>(null)
  const [newIp, setNewIp] = useState('')
  const v = view.data
  if (view.loading) return <section className="card"><h2>{t('专线入口')}</h2><Empty>{t('加载中…')}</Empty></section>
  if (!v) return null
  const st = v.state
  const editing = form !== null || !v.configured
  const urlVal = form?.url ?? v.apiUrl ?? ''
  const keyVal = form?.key ?? ''
  const effTab = tab ?? (st?.mode === 'ip' ? 'ip' : 'province')
  const provVal = prov ?? st?.province ?? ''
  const provLabel = st?.provinces.find((p) => p.value === st.province)?.label ?? st?.province ?? ''

  const saveConfig = (body: Record<string, unknown>, msg?: string) => act.run(async () => {
    await put(`/nodes/${node.id}/line-access/config`, body)
    setForm(null)
    view.reload()
  }, msg ?? t('已保存（已通过专线商校验）'))
  const applyProvince = () => act.run(async () => {
    await post(`/nodes/${node.id}/line-access/province`, { province: provVal })
    view.reload()
  }, t('已切换到省白模式'))
  const addIp = async () => {
    const ip = newIp.trim()
    if (!ip || !st) return
    if (st.limit > 0 && st.count >= st.limit && !st.whitelist.includes(ip)) {
      const ok = await confirm(t('名单已满，添加将顶掉最早的条目 ') + (st.whitelist[0] ?? '') + t('，继续？'), { danger: true })
      if (!ok) return
    }
    const r = await act.run(() => post<{ removedIp?: string }>(`/nodes/${node.id}/line-access/whitelist`, { ip }))
    if (r) {
      setNewIp('')
      if (r.removedIp) toast(t('名单已满，已顶掉最早条目 ') + r.removedIp)
      view.reload()
    }
  }
  const removeIp = (ip: string) => act.run(async () => {
    await del(`/nodes/${node.id}/line-access/whitelist?ip=${encodeURIComponent(ip)}`)
    view.reload()
  }, t('已删除'))
  const removeConfig = async () => {
    if (!(await confirm(t('删除该节点的专线接入配置？之后需重新填写地址与密钥。'), { danger: true }))) return
    await act.run(async () => {
      await del(`/nodes/${node.id}/line-access/config`)
      view.reload()
    }, t('配置已删除'))
  }

  return (
    <section className="card">
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <h2>{t('专线入口')}</h2>
        {v.configured && !editing && (
          <span className="row">
            <GlassButton size="sm" disabled={act.busy} onClick={() => setForm({ url: v.apiUrl ?? '', key: '' })}>{t('修改配置')}</GlassButton>
            <GlassButton size="sm" danger disabled={act.busy} onClick={removeConfig}>{t('删除配置')}</GlassButton>
          </span>
        )}
      </div>
      <p className="note">{t('专线商按来源放行入口：省白模式按来源省份放行，IP 白名单只放行名单内的地址。状态实时读取自专线商，面板不保存副本。')}</p>

      {editing ? (
        <div>
          <Field label={t('产品 API 地址')} hint={t('专线商产品页给出的完整地址（含 hosting_id）')}>
            <GlassFieldInput inputClassName="mono" value={urlVal} onChange={(e) => setForm({ url: e.target.value, key: keyVal })} placeholder="https://www.mkcloud.net/index.php?m=provincewhitelist&hosting_id=…" />
          </Field>
          <Field label={t('产品 API Key')} hint={v.configured ? t('留空不改') : t('一个密钥只管一个产品')}>
            <GlassFieldInput inputClassName="mono" type="password" value={keyVal} onChange={(e) => setForm({ url: urlVal, key: e.target.value })} placeholder={v.configured ? t('留空不改') : ''} />
          </Field>
          <div className="row">
            <GlassButton size="md" material="tinted" disabled={act.busy || !urlVal || (!v.configured && !keyVal)} onClick={() => saveConfig({ apiUrl: urlVal, ...(keyVal ? { apiKey: keyVal } : {}) })}>{t('保存并校验')}</GlassButton>
            {v.configured && <GlassButton size="md" disabled={act.busy} onClick={() => setForm(null)}>{t('取消')}</GlassButton>}
          </div>
        </div>
      ) : (
        <div>
          <div className="row small" style={{ justifyContent: 'space-between' }}>
            <span className="mono">{v.apiUrl}</span>
            <Switch label={t('启用')} on={!!v.enabled} onChange={(on) => saveConfig({ apiUrl: v.apiUrl, enabled: on }, on ? t('已启用') : t('已停用'))} />
          </div>
          {v.enabled && v.stateError && (
            <div className="note bad" style={{ marginTop: 10 }}>
              {t('专线商状态读取失败：')}{v.stateError}
              <GlassButton size="sm" style={{ marginLeft: 8 }} onClick={() => view.reload()}>{t('重试')}</GlassButton>
            </div>
          )}
          {v.enabled && st && (
            <div style={{ marginTop: 10 }}>
              <div className="seg">
                <button type="button" className={'opt' + (effTab === 'province' ? ' on' : '')} onClick={() => setTab('province')}>
                  {t('省白模式')}<small>{st.mode === 'province' ? t('当前') + ' · ' + provLabel : provLabel}</small>
                </button>
                <button type="button" className={'opt' + (effTab === 'ip' ? ' on' : '')} onClick={() => setTab('ip')}>
                  {t('IP 白名单')}<small>{st.mode === 'ip' ? t('当前') + ' · ' : ''}{st.count}/{st.limit} {t('条')}</small>
                </button>
              </div>
              {effTab === 'province' ? (
                <div style={{ marginTop: 10 }}>
                  <Field label={t('来源省份')} hint={t('应用后切到省白模式，IP 名单随之停用')}>
                    <GlassSelectField value={provVal} onChange={(e) => setProv(e.target.value)}>
                      {st.provinces.map((p) => <option key={p.value} value={p.value}>{p.label}</option>)}
                    </GlassSelectField>
                  </Field>
                  <GlassButton size="md" material="tinted" disabled={act.busy || (st.mode === 'province' && provVal === st.province)} onClick={applyProvince}>{t('应用省份')}</GlassButton>
                </div>
              ) : (
                <div style={{ marginTop: 10 }}>
                  {st.whitelist.map((ip) => (
                    <div key={ip} className="row small" style={{ justifyContent: 'space-between', padding: '4px 0' }}>
                      <span className="mono">{ip}</span>
                      <GlassButton size="sm" danger disabled={act.busy || st.count <= 1} onClick={() => removeIp(ip)}>{t('删除')}</GlassButton>
                    </div>
                  ))}
                  {st.count <= 1 && <p className="note">{t('仅剩一条时不能删除（厂商限制），切回省白模式即退出 IP 模式。')}</p>}
                  <div className="row" style={{ marginTop: 8 }}>
                    <GlassFieldInput inputClassName="mono" value={newIp} onChange={(e) => setNewIp(e.target.value)} placeholder="203.0.113.10" />
                    <GlassButton size="md" material="tinted" disabled={act.busy || !newIp.trim()} onClick={addIp}>{t('添加')}</GlassButton>
                  </div>
                  <p className="note">{t('只接受单个 IPv4 地址；添加第一条即切到 IP 模式。名单已满时添加会顶掉最早的条目。')}</p>
                </div>
              )}
            </div>
          )}
        </div>
      )}
    </section>
  )
}
