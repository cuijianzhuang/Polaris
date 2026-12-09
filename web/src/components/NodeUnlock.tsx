import { useState } from 'react'
import { get, put } from '../api'
import { t } from '../i18n'
import { GlassButton, GlassFieldInput, GlassSelectField } from './glass'
import { Empty, Field, Switch, useAction, useLoad } from './ui'

// Self-hosted DNS unlock (design docs/design/dns-unlock.md): a node can
// serve as an unlock backend (SNI egress + steering resolver) and/or
// consume another backend's unlock via injected kernel DNS policy.

export type UnlockBulk = { nodes: Record<string, { backend: boolean; consumerOf: string }> }

type UnlockView = {
  nodeId: string; backendEnabled: boolean; dnsPort: number; consumerOf: string
  consumers: { nodeId: string; name: string }[]; agentSupported: boolean; domainCount: number; listVersion: string
  backends: { nodeId: string; name: string }[]
}

// UnlockBadges marks backend / consumer roles in the node list.
export function UnlockBadges({ data, names }: { data?: { backend: boolean; consumerOf: string }; names?: Record<string, string> }) {
  if (!data) return null
  return (
    <>
      {data.backend && <span className="mbadge ok" title={t('该节点是 DNS 解锁后端')}>{t('解锁后端')}</span>}
      {data.consumerOf && <span className="mbadge" title={t('流媒体域名经后端节点解锁')}>{t('解锁')} → {names?.[data.consumerOf] ?? data.consumerOf}</span>}
    </>
  )
}

export function NodeUnlockCard({ node }: { node: { id: string; name: string } }) {
  const view = useLoad((signal) => get<UnlockView>(`/nodes/${node.id}/unlock`, signal), [node.id])
  const [port, setPort] = useState('')
  const [consumerOf, setConsumerOf] = useState<string | null>(null)
  const save = useAction()
  const v = view.data
  if (view.loading) return <section className="card"><h2>{t('DNS 解锁')}</h2><Empty>{t('加载中…')}</Empty></section>
  if (!v) return null
  const portVal = port === '' ? String(v.dnsPort) : port
  const consumerVal = consumerOf ?? v.consumerOf
  const apply = (patch: Record<string, unknown>) => save.run(async () => {
    await put(`/nodes/${node.id}/unlock`, patch)
    view.reload()
  }, t('已保存，配置将下发到节点'))
  return (
    <section className="card">
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <h2 style={{ margin: 0 }}>{t('DNS 解锁')}</h2>
        <span className="tag">{t('域名列表')} v{v.listVersion} · {v.domainCount} {t('个域名')}</span>
      </div>
      <div style={{ marginTop: 10 }}>
        <Field label={t('作解锁后端')} hint={v.agentSupported ? t('开启后本节点对外提供 SNI 出口与解锁 DNS，消费节点的流媒体流量将从本节点出网') : t('当前 Agent 不支持（需升级 Agent）')}>
          <label className="row small">
            <Switch label={t('作解锁后端')} on={v.backendEnabled} disabled={!v.agentSupported || save.busy} onChange={(x) => apply({ backendEnabled: x })} />
            {v.backendEnabled ? t('已开启') : t('开启')}
          </label>
        </Field>
        {v.backendEnabled && (
          <Field label={t('解锁 DNS 端口')} htmlFor="unlock-dns-port">
            <span className="row small">
              <GlassFieldInput id="unlock-dns-port" type="number" min={1} max={65535} style={{ width: 110 }} value={portVal} onChange={(e) => setPort(e.target.value)} />
              <GlassButton size="sm" disabled={save.busy || portVal === String(v.dnsPort)} onClick={() => apply({ dnsPort: Number(portVal) })}>{t('保存')}</GlassButton>
            </span>
          </Field>
        )}
        {v.backendEnabled && (
          <p className="small mute" style={{ margin: '4px 0 0' }}>
            {v.consumers.length ? `${t('消费节点')}：${v.consumers.map((x) => x.name).join('、')}` : t('尚无消费节点使用本后端')}
          </p>
        )}
        <Field label={t('作消费节点')} hint={t('本节点的流媒体/AI 域名解析将经所选后端解锁（sing-box / mihomo / xray 生效）')}>
          <GlassSelectField aria-label={t('作消费节点')} value={consumerVal} onChange={(e) => { setConsumerOf(e.target.value); apply({ consumerOf: e.target.value }) }}>
            <option value="">{t('不使用解锁后端')}</option>
            {v.backends.map((b) => <option key={b.nodeId} value={b.nodeId}>{b.name}</option>)}
          </GlassSelectField>
        </Field>
      </div>
    </section>
  )
}
