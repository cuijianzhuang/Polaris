import { useEffect, useState } from 'react'
import { get, put } from '../api'
import { t } from '../i18n'
import type { Inbound, Node, NodeGameView } from '../types'
import { GlassButton, GlassSelectField } from './glass'
import { Empty, Field, Switch, useAction, useLoad } from './ui'

// Game-acceleration role card on the node page (design
// docs/design/game-acceleration.md D1, batch 6): which game-protocol
// inbound carries game traffic, which game / region keys the node
// serves, and the line label shown to users. The API validates the
// role (node online, inbound is an enabled game-protocol inbound of
// this node) and rejects loudly instead of degrading at spec time.

// GAME_PROTOCOLS mirrors model.GameProtocols (the server enforces
// the same set); GAME_SESSION_PROTOCOLS mirrors
// model.GameSessionProtocols — only those inbounds can meter
// sessions and carry time-billed users (§11).
const GAME_PROTOCOLS = ['hysteria2', 'tuic', 'shadowsocks']
const GAME_SESSION_PROTOCOLS = ['hysteria2']

type Form = { enabled: boolean; lineType: string; inboundId: string; services: string[]; disabled: boolean }

export function NodeGameCard({ node }: { node: Node }) {
  const view = useLoad((signal) => get<NodeGameView>(`/nodes/${node.id}/game`, signal), [node.id])
  const inbounds = useLoad((signal) => get<Inbound[]>('/inbounds', signal))
  const [form, setForm] = useState<Form | null>(null)
  const save = useAction()
  const v = view.data
  useEffect(() => {
    if (v) setForm({ enabled: v.enabled, lineType: v.lineType, inboundId: v.inboundId, services: v.services ?? [], disabled: v.disabled })
  }, [v?.nodeId, v?.enabled, v?.lineType, v?.inboundId, v?.disabled, JSON.stringify(v?.services ?? [])]) // eslint-disable-line react-hooks/exhaustive-deps
  if (view.loading) return <section className="card"><h2>{t('游戏加速')}</h2><Empty>{t('加载中…')}</Empty></section>
  if (!v || !form) return null
  const gameIns = (inbounds.data ?? []).filter((i) => i.nodeId === node.id && GAME_PROTOCOLS.includes(i.protocol.type))
  const selected = gameIns.find((i) => i.id === form.inboundId)
  const sessionLess = !!selected && !GAME_SESSION_PROTOCOLS.includes(selected.protocol.type)
  const timeCapable = (node.agentFeatures ?? []).includes('game-time-v1')
  const dirty = JSON.stringify(form) !== JSON.stringify({ enabled: v.enabled, lineType: v.lineType, inboundId: v.inboundId, services: v.services ?? [], disabled: v.disabled })
  const apply = () => save.run(async () => {
    await put(`/nodes/${node.id}/game`, form)
    view.reload()
  }, t('已保存，配置将下发到节点'))
  return (
    <section className="card">
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <h2 style={{ margin: 0 }}>{t('游戏加速')}</h2>
        <span className="row" style={{ gap: 6 }}>
          {timeCapable
            ? <span className="tag ok" title="game-time-v1">{t('支持计时计费')}</span>
            : <span className="tag warn" title="game-time-v1">{t('不支持计时计费')}</span>}
          {v.enabled && !v.disabled && <span className="tag info-tag">{t('游戏节点')}</span>}
        </span>
      </div>
      <div style={{ marginTop: 10 }}>
        <Field label={t('设为游戏节点')} hint={t('开启后，所选游戏入站的用户集会被游戏身份整表替换；该入站不要再绑普通用户')}>
          <label className="row small">
            <Switch label={t('设为游戏节点')} on={form.enabled} disabled={save.busy} onChange={(x) => setForm({ ...form, enabled: x })} />
            {form.enabled ? t('已开启') : t('开启')}
          </label>
        </Field>
        {form.enabled && (
          <Field label={t('停用游戏服务（本节点）')} hint={t('停用后本节点不下发任何游戏身份、也不出现在用户游戏配置里；普通入站不受影响，角色配置保留')}>
            <label className="row small">
              <Switch label={t('停用游戏服务')} on={form.disabled} disabled={save.busy} onChange={(x) => setForm({ ...form, disabled: x })} />
              {form.disabled ? t('已停用') : t('服务中')}
            </label>
          </Field>
        )}
        <div className="form-grid">
          <Field label={t('游戏入站')} htmlFor="ng-inbound" hint={gameIns.length === 0 ? t('本节点还没有可用的游戏入站（Hysteria2 / TUIC / Shadowsocks），先在入站页新建一个') : t('必须是本节点已启用的游戏入站（Hysteria2 / TUIC / Shadowsocks）')}>
            <GlassSelectField id="ng-inbound" value={form.inboundId} disabled={save.busy} onChange={(e) => setForm({ ...form, inboundId: e.target.value })}>
              <option value="">{t('选择入站')}</option>
              {gameIns.map((i) => <option key={i.id} value={i.id}>{i.tag} · :{i.port}{i.enabled ? '' : t('（已停用）')}</option>)}
            </GlassSelectField>
          </Field>
          <Field label={t('线路类型')} htmlFor="ng-line" hint={t('只用于向用户说明线路，不改变转发行为')}>
            <GlassSelectField id="ng-line" value={form.lineType} disabled={save.busy} onChange={(e) => setForm({ ...form, lineType: e.target.value })}>
              <option value="">{t('不标注')}</option>
              <option value="iplc">IPLC</option>
              <option value="iepl">IEPL</option>
              <option value="ix">IX</option>
              <option value="bgp">BGP</option>
            </GlassSelectField>
          </Field>
        </div>
        <Field label={t('服务游戏 / 区服')} hint={t('不选 = 目录全部；用户的权益区服与节点区服有交集才会被下发到本节点。目录在「设置 → 游戏加速」维护')}>
          <div className="row" style={{ flexWrap: 'wrap', gap: 6 }}>
            {v.catalog.map((sv) => {
              const on = form.services.includes(sv.key)
              return (
                <button key={sv.key} type="button" className={'chip' + (on ? ' on' : '')} aria-pressed={on} disabled={save.busy}
                  onClick={() => setForm({ ...form, services: on ? form.services.filter((x) => x !== sv.key) : [...form.services, sv.key] })}>{sv.name}</button>
              )
            })}
            {v.catalog.length === 0 && <span className="hint">{t('游戏目录为空')}</span>}
            {form.services.length === 0 && v.catalog.length > 0 && <span className="hint">{t('未选择 = 全部游戏')}</span>}
          </div>
        </Field>
        {form.enabled && sessionLess && (
          <div className="note warn">{t('所选入站不支持计时会话计量：按时长计费的用户不会被下发到本节点，按流量计费不受影响。计时计费目前仅支持 Hysteria2 入站。')}</div>
        )}
        {!timeCapable && (
          <div className="note warn">{t('本节点 Agent 未上报 game-time-v1（计时会话计量）：按时长计费的用户不会被下发到本节点，按流量计费不受影响。升级 Agent 并确保 Hysteria2 内核已启用后自动恢复。')}</div>
        )}
        <div className="row">
          <GlassButton size="sm" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={!dirty || save.busy} onClick={apply}>{t('保存')}</GlassButton>
          {(v.region || v.flag) && <span className="small mute">{t('出口地区：{region}', { region: v.region || v.flag })}</span>}
        </div>
      </div>
    </section>
  )
}
