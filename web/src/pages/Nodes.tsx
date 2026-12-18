import TrafficMeterHealth from '../components/TrafficMeterHealth'
import {GlassButton, GlassFieldInput, GlassSelectField} from '../components/glass'
import CountryFlag, { FlagText } from '../components/CountryFlag'
import NodeNetworkTools from '../components/NodeNetworkTools'
import { NodeUnlockCard } from '../components/NodeUnlock'
import { NodeLineAccessCard } from '../components/NodeLineAccess'
import { NodeGameCard } from '../components/NodeGame'
import { useEffect, useMemo, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { del, get, post, put } from '../api'
import { useNodes, useScope } from '../App'
import TrafficChart from '../components/TrafficChart'
import NodeMetrics from '../components/NodeMetrics'
import NodeExternalMetrics from '../components/NodeExternalMetrics'
import LimitedUsers from '../components/LimitedUsers'
import { NetUsage, NodeActivity, nodeDisplayName, NodeReviewBadge } from '../components/NodeCard'
import NodeBrowser, { type NodeReviewAction } from '../components/NodeBrowser'
import NodeProvider from '../components/NodeProvider'
import NetCollectionHealth from '../components/NetCollectionHealth'
import { MemberCores, MemberInbounds, MemberNodeForm } from '../components/MemberNodes'
import { ProTag, useFeature } from '../components/License'
import { CopyBox, copyText, Drawer, Empty, Field, Modal, PageHeader, Switch, useAction, useConfirm, useLoad, usePoll, useToast } from '../components/ui'
import { PageSizeSelect, usePageSize } from '../components/PageSize'
import { ago, bytes, coreColor, coreLabel, datetime, dispatchBlockText, protoLabel, uptime, userStatus, GB, netUsed, coreInstalling } from '../format'
import VersionPicker from '../components/VersionPicker'
import RolloutPanel, { defaultStaged, StagedFields, startRollout, type StagedOpts } from '../components/Rollouts'
import { t } from '../i18n'
import type { CapSet, Core, CoreType, Node, NodeTraffic, Revision, User } from '../types'

// useCoreDefaults returns the version each core type gets when added
// (the configured default, or the newest release when it is "latest").
function useCoreDefaults(): Record<string, string> {
  const [d, setD] = useState<Record<string, string>>({})
  useEffect(() => {
    let live = true
    get<Record<string, string>>('/core-defaults').then((r) => { if (live) setD(r) }).catch(() => {})
    return () => { live = false }
  }, [])
  return d
}

function capsSummary(c?: CapSet): string[] {
  if (!c) return []
  const out = new Set<string>()
  for (const x of c.combos ?? []) {
    out.add(protoLabel[x.protocol])
    if (x.security === 'reality') out.add('REALITY')
    if (x.transport === 'xhttp') out.add('XHTTP')
    if (x.transport === 'kcp') out.add('mKCP')
  }
  if (c.flows?.length) out.add('Vision')
  return [...out]
}

const LINE_PRESETS = ['普通', 'BGP', 'CN2 GIA', 'CN2 GT', 'IEPL', 'IPLC', 'CMI', '9929', '4837'] // i18n-ignore: line names are proper nouns
const vparts = (v: string) => v.replace(/^v/, '').split('.').map((x) => parseInt(x, 10) || 0)
export const versionLess = (a: string, b: string) => {
  const pa = vparts(a), pb = vparts(b)
  for (let i = 0; i < Math.max(pa.length, pb.length); i++) if ((pa[i] ?? 0) !== (pb[i] ?? 0)) return (pa[i] ?? 0) < (pb[i] ?? 0)
  return false
}

/** Upgrade one core type on many nodes at once. */
export function BatchCoreUpgrade({ nodes, latest, onClose, onDone }: { nodes: Node[]; latest: Record<string, string>; onClose: () => void; onDone: () => void }) {
  const types = [...new Set(nodes.flatMap((n) => n.cores.map((c) => c.type)))] as CoreType[]
  const [type, setType] = useState<CoreType>(types[0] ?? 'xray')
  const [version, setVersion] = useState(latest[types[0] ?? 'xray'] ?? '')
  const withCore = nodes.filter((n) => n.cores.some((c) => c.type === type))
  const [ids, setIds] = useState<string[]>(withCore.map((n) => n.id))
  const { busy, run } = useAction()
  const [staged, setStaged] = useState<StagedOpts>(defaultStaged)
  const pick = (t: CoreType) => {
    setType(t); setVersion(latest[t] ?? '')
    setIds(nodes.filter((n) => n.cores.some((c) => c.type === t)).map((n) => n.id))
  }
  return (
    <Modal title={t('批量升级内核')} onClose={onClose} footer={<>
      <GlassButton size="md" onClick={onClose}>{t('取消')}</GlassButton>
      <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !version || !ids.length} onClick={() => run(async () => {
        if (staged.staged) {
          await startRollout({ kind: 'core', coreType: type, version, nodeIds: ids }, staged)
          onDone()
          return
        }
        const r = await post<{ results: { nodeId: string; ok: boolean; error?: string }[] }>('/cores/upgrade', { type, version, nodeIds: ids })
        const bad = r.results.filter((x) => !x.ok)
        if (bad.length) throw new Error(bad.map((x) => `${nodes.find((n) => n.id === x.nodeId)?.name}${t('：')}${x.error}`).join(t('；')))
        onDone()
      }, staged.staged ? t('已开始小批升级，进度见页面顶部') : t('已下发：{n} 个节点切换到 v{v}', { n: ids.length, v: version }))}>{t('升级 {n} 个节点', { n: ids.length })}</GlassButton>
    </>}>
      <div className="sub" style={{ margin: 0 }}>{t('旧版本保留在节点上；新版本启动失败时 Agent 会自动回退，之后也可一键回退。')}</div>
      <Field label={t('内核')}>
        <div className="row">{types.map((t) => <button key={t} type="button" className={'chip' + (type === t ? ' on' : '')} onClick={() => pick(t)}>{coreLabel[t]}</button>)}</div>
      </Field>
      <VersionPicker type={type} value={version} onChange={setVersion}
        current={withCore.map((n) => n.cores.find((c) => c.type === type)?.version ?? '')}
        hint={latest[type] ? t('GitHub 最新稳定版 v{v}', { v: latest[type] }) : undefined} />
      <Field label={t('节点')}>
        <div className="pick-list">
          {withCore.map((n) => {
            const cur = n.cores.find((c) => c.type === type)
            return (
              <label key={n.id} className="chk">
                <input type="checkbox" checked={ids.includes(n.id)} onChange={(e) => setIds(e.target.checked ? [...ids, n.id] : ids.filter((x) => x !== n.id))} />
                {n.name}<span className="mono small mute">v{cur?.version}{cur && version && cur.version === version ? t('（已是）') : ''}</span>
              </label>
            )
          })}
        </div>
      </Field>
      <StagedFields value={staged} onChange={setStaged} />
    </Modal>
  )
}

/** Upgrade every outdated agent, staged by default. */
function UpgradeAgentsModal({ count, version, onClose, onDone }: { count: number; version: string; onClose: () => void; onDone: () => void }) {
  const [staged, setStaged] = useState<StagedOpts>(defaultStaged)
  const { busy, run } = useAction()
  return (
    <Modal title={t('升级全部 Agent')} onClose={onClose} footer={<>
      <GlassButton size="md" onClick={onClose}>{t('取消')}</GlassButton>
      <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy} onClick={() => run(async () => {
        if (staged.staged) {
          await startRollout({ kind: 'agent' }, staged)
        } else {
          // One batch for every outdated node, as a rollout in the
          // background; the call only starts it.
          await post('/nodes/upgrade-agents')
        }
        onDone()
      }, staged.staged ? t('已开始小批升级，进度见页面顶部') : t('已开始升级全部 Agent，进度见页面顶部'))}>{t('升级 {n} 个节点', { n: count })}</GlassButton>
    </>}>
      <div className="sub" style={{ margin: 0 }}>{t('把 {n} 个节点的 Agent 升级到 v{v}。每个节点的内核会重启，连接会中断几秒。', { n: count, v: version })}</div>
      <StagedFields value={staged} onChange={setStaged} />
    </Modal>
  )
}

type NodeUser = { id: string; username: string; status: string; via: string[]; inbounds: number; up: number; down: number; onlineIps: string[] }

const viaLabel = (v: string) => (v === 'node' ? t('整台节点') : v === 'inbound' ? t('单独入站') : t('分组 · {name}', { name: v.replace(/^group:/, '') }))


/** Users authorised on this node, how they got access, and their usage here. */
function NodeUsers({ node }: { node: Node }) {
  const [q, setQ] = useState('')
  const [page, setPage] = useState(0)
  const [pageSize, setPageSize] = usePageSize()
  useEffect(() => setPage(0), [q, node.id, pageSize])
  const list = useLoad((signal) => get<{ items: NodeUser[]; total: number; online: number }>(
    `/nodes/${node.id}/users?limit=${pageSize}&offset=${page * pageSize}&q=${encodeURIComponent(q)}`, signal), [node.id, q, page, pageSize])
  const [picking, setPicking] = useState(false)
  const { busy, run } = useAction()
  const confirm = useConfirm()
  const rows = list.data?.items ?? []
  const total = list.data?.total ?? 0
  const online = list.data?.online ?? 0
  useEffect(() => { const maxPage = Math.max(0, Math.ceil(total / pageSize) - 1); if (page > maxPage) setPage(maxPage) }, [total, page, pageSize])
  return (
    <div className="card flush" style={{ gridColumn: '1 / -1' }}>
      <div className="ctitle" style={{ padding: '12px 16px 4px', flexWrap: 'wrap', rowGap: 8 }}>
        <span>{t('用户')} <span className="sub" style={{ margin: 0, fontWeight: 400 }}>{t('{n} 个有权使用 · {online} 个在线', { n: total, online })}</span></span>
        <div className="row">
          <GlassFieldInput type="search" style={{ width: 180 }} placeholder={t('搜索用户名')} aria-label={t('搜索用户')} value={q} onChange={(e) => setQ(e.target.value)} />
          <PageSizeSelect value={pageSize} onChange={setPageSize} />
          <GlassButton size="sm" onClick={() => setPicking(true)}>+ {t('绑定用户')}</GlassButton>
        </div>
      </div>
      {rows.length === 0 ? <Empty>{list.loading ? t('加载中…') : q ? t('没有匹配的用户') : t('还没有用户能使用此节点。可在这里绑定用户，或在用户 / 分组中授权。')}</Empty> : (
        <div className="scroll">
          <table>
            <thead><tr><th>{t('用户')}</th><th>{t('状态')}</th><th>{t('授权方式')}</th><th>{t('可用入站')}</th><th>{t('本节点流量（30 天）')}</th><th>{t('在线 IP')}</th><th></th></tr></thead>
            <tbody>
              {rows.map((r) => {
                const st = userStatus[r.status] ?? { label: r.status, cls: 'off' }
                return (
                  <tr key={r.id}>
                    <td style={{ fontWeight: 500 }}>{r.onlineIps.length > 0 && <span className="dot live" style={{ background: 'var(--ok)', color: 'var(--ok)' }} />}{r.username}</td>
                    <td><span className={'st ' + st.cls}>{st.label}</span></td>
                    <td>{r.via.map((v) => <span key={v} className={'tag' + (v === 'node' ? ' xray' : '')}>{viaLabel(v)}</span>)}</td>
                    <td className="mono">{r.inbounds}</td>
                    <td className="mono">↑ {bytes(r.up)} · ↓ {bytes(r.down)}</td>
                    <td className="mono small">{r.onlineIps.join(', ') || '—'}</td>
                    <td style={{ textAlign: 'right' }}>
                      {r.via.includes('node') && (
                        <button className="link" type="button" style={{ color: 'var(--bad)' }} disabled={busy} onClick={async () => {
                          if (await confirm(t('解除 {user} 对 {node} 的整台绑定？', { user: r.username, node: node.name }) + (r.via.length > 1 ? '\n' + t('（通过分组 / 单独入站的授权仍然保留）') : ''), { danger: true, ok: t('解绑') }))
                            run(async () => { await post(`/nodes/${node.id}/users`, { userIds: [r.id], detach: true }); list.reload() }, t('已解绑'))
                        }}>{t('解绑')}</button>
                      )}
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
      {total > pageSize && (
        <div className="row" style={{ padding: '10px 16px' }}>
          <span className="small mute">{t('第 {from}–{to} 个，共 {total} 个', { from: page * pageSize + 1, to: Math.min(total, (page + 1) * pageSize), total })}</span>
          <GlassButton size="sm" disabled={page === 0} onClick={() => setPage(page - 1)}>{t('上一页')}</GlassButton>
          <GlassButton size="sm" disabled={(page + 1) * pageSize >= total} onClick={() => setPage(page + 1)}>{t('下一页')}</GlassButton>
        </div>
      )}
      {picking && <PickUsers exclude={rows.filter((r) => r.via.includes('node')).map((r) => r.id)} onClose={() => setPicking(false)} onPick={(ids) => run(async () => {
        await post(`/nodes/${node.id}/users`, { userIds: ids }); setPicking(false); list.reload()
      }, t('已绑定 {n} 个用户', { n: ids.length }))} />}
    </div>
  )
}

function PickUsers({ exclude, onClose, onPick }: { exclude: string[]; onClose: () => void; onPick: (ids: string[]) => void }) {
  const [q, setQ] = useState('')
  // Server-side search (same /users parameters as the user list):
  // the picker only ever holds one page of candidates, however many
  // users the panel has.
  const users = useLoad((signal) => get<{ items: User[]; total: number }>(`/users?limit=100&q=${encodeURIComponent(q)}`, signal), [q])
  const [ids, setIds] = useState<string[]>([])
  const shown = (users.data?.items ?? []).filter((u) => !exclude.includes(u.id))
  return (
    <Modal title={t('绑定用户到此节点')} onClose={onClose} footer={<>
      <GlassButton size="md" onClick={onClose}>{t('取消')}</GlassButton>
      <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={!ids.length} onClick={() => onPick(ids)}>{t('绑定')} {ids.length || ''}</GlassButton>
    </>}>
      <div className="sub" style={{ margin: 0 }}>{t('整台绑定：用户可使用本节点的全部入站，以后新增的入站也自动生效。')}</div>
      <GlassFieldInput placeholder={t('搜索用户名')} value={q} onChange={(e) => setQ(e.target.value)} autoFocus />
      <div className="pick-list">
        {shown.map((u) => (
          <label key={u.id} className="chk">
            <input type="checkbox" checked={ids.includes(u.id)} onChange={(e) => setIds(e.target.checked ? [...ids, u.id] : ids.filter((x) => x !== u.id))} />
            {u.username}<span className="small mute">{u.remark}</span>
          </label>
        ))}
        {shown.length === 0 && <div className="mute small">{users.loading ? t('加载中…') : t('没有可绑定的用户')}</div>}
        {(users.data?.total ?? 0) > (users.data?.items.length ?? 0) && <div className="mute small">{t('共 {n} 个用户，仅显示前 100 个，请用搜索缩小范围', { n: users.data?.total ?? 0 })}</div>}
      </div>
    </Modal>
  )
}

type Install = { cmd: string; nodeId: string }

/** Install command with download / mirror variants and a live "waiting for the node" state. */
function InstallModal({ install, node, onClose }: { install: Install; node?: Node; onClose: () => void }) {
  const [tool, setTool] = useState<'curl' | 'wget'>('curl')
  const [mirror, setMirror] = useState('')
  const [wasOnline] = useState(node?.status === 'online')
  // The panel hands out a one-click link (…/j/<token>) that serves install.sh
  // with the token inside; older panels gave `install.sh | bash -s -- --token`.
  const link = install.cmd.match(/(https?:\/\/\S+\/j\/[A-Za-z0-9_-]+)/)?.[1] ?? ''
  const base = (link ? link.replace(/\/j\/[^/]+$/, '') : install.cmd.match(/(\S+)\/install\.sh/)?.[1]) ?? ''
  const token = link ? link.split('/j/')[1] : install.cmd.match(/--token\s+(\S+)/)?.[1] ?? ''
  const script = `${base}/install.sh`
  const fetchCmd = tool === 'curl' ? `curl -fsSL ${script}` : `wget -qO- ${script}`
  const extra = mirror.trim() ? ` --mirror ${mirror.trim()}` : ''
  const get = (u: string) => (tool === 'curl' ? `curl -fsSL ${u}` : `wget -qO- ${u}`)
  const cmd = link ? `${get(link)} | bash${extra ? ' -s --' + extra : ''}` : `${fetchCmd} | bash -s -- --token ${token}${extra}`
  const online = node?.status === 'online' && !wasOnline
  return (
    <Modal title={t('安装节点 · {name}', { name: node?.name ?? '' })} onClose={onClose} wide>
      <ol className="isteps">
        <li className="done"><b>{t('复制命令')}</b><span>{t('24 小时内有效，仅能使用一次')}</span></li>
        <li className={online ? 'done' : 'active'}><b>{t('在节点服务器以 root 执行')}</b><span>{t('自动检查连通性、下载并校验 Agent、注册上线')}</span></li>
        <li className={online ? 'done' : ''}><b>{online ? t('节点已上线') : t('等待节点连接…')}</b><span>{online ? t('Agent {v} 已接入，内核将按需安装', { v: node?.agentVersion ?? '' }) : t('执行完成后这里会自动更新')}</span></li>
      </ol>
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <div className="seg" style={{ width: 200 }}>
          {(['curl', 'wget'] as const).map((t) => <button key={t} type="button" className={'opt' + (tool === t ? ' on' : '')} onClick={() => setTool(t)}>{t}</button>)}
        </div>
        <input className="input mono" style={{ flex: 1, minWidth: 220 }} value={mirror} onChange={(e) => setMirror(e.target.value)} placeholder={t('GitHub 镜像（可选，如 https://ghfast.top/）')} aria-label={t('GitHub 镜像')} />
      </div>
      <CopyBox text={cmd} />
      {link && <div className="hint">{t('节点上已有')} <span className="mono">polaris</span> {t('命令时，也可以执行')} <span className="mono">polaris join {link}</span>{t('，或在 polaris 菜单「更换主控」里粘贴这条链接。')}</div>}
      {online ? <div className="note ok-note">{t('节点已成功接入，可以关闭此窗口，到「入站」中为它添加服务。')}</div>
        : <div className="wait-line"><span className="pulse" />{t('等待节点连接')}</div>}
      <details className="more">
        <summary>{t('本机安装、升级与卸载')}</summary>
        <div className="small" style={{ display: 'grid', gap: 8, marginTop: 8 }}>
          <div>{t('在')}<b>{t('主控服务器本机')}</b>{t('安装节点：直接执行上面的命令即可，脚本会自动改用 127.0.0.1 连接；也可在主控上运行')} <span className="mono">polaris node</span>{t('（或菜单 18）一键完成。')}</div>
          <div>{t('安装后在节点上输入')} <span className="mono">polaris</span> {t('打开节点管理菜单：状态、日志、升级、更换主控、卸载。')}</div>
          <div>{t('完整写法（不用一键链接时）：')}<span className="mono">{fetchCmd} | bash -s -- --token {token}</span></div>
          <div>{t('升级 Agent 到面板版本：')}<span className="mono">polaris agent upgrade</span>{t('，或')} <span className="mono">{fetchCmd} | bash -s -- --upgrade</span></div>
          <div>{t('卸载：')}<span className="mono">polaris agent uninstall</span>{t('，或')} <span className="mono">{fetchCmd} | bash -s -- --uninstall</span>{t('（加')} <span className="mono">--purge</span> {t('删除数据）')}</div>
          <div className="mute">{t('Agent 主动连接主控，节点无需开放管理端口，NAT 后的机器也能接入；主控需放行节点接入端口（默认 9443）。')}</div>
        </div>
      </details>
    </Modal>
  )
}

function NodeForm({ node, onClose, onSaved }: { node?: Node; onClose: () => void; onSaved: (install?: Install) => void }) {
  const { nodes } = useNodes()
  // A user-owned node's visible name is its displayName; the internal name
  // (un-<id>) is never shown or edited here, and user nodes never relay.
  const isUserNode = !!node?.ownerId
  const [relayFor, setRelayFor] = useState<string[]>(node?.relayFor ?? [])
  const relayTargets = nodes.filter((n) => n.id !== node?.id && !n.ownerId)
  const [f, setF] = useState({
    name: node?.name ?? '', displayName: node?.displayName ?? '', publicName: node?.publicName ?? '', address: node?.address ?? '', domain: node?.domain ?? '', region: node?.region ?? '',
    flag: node?.flag ?? '', lat: node?.lat != null ? String(node.lat) : '', lng: node?.lng != null ? String(node.lng) : '', labels: (node?.labels ?? []).join(', '), trafficRate: node?.trafficRate ?? 1, level: node?.level ?? 0, line: node?.line ?? '',
    netLimitGb: node?.netLimit ? +(node.netLimit / GB).toFixed(2) : 0, netMode: node?.netMode || 'sum', netResetDay: node?.netResetDay ?? 1, netWarnPct: node?.netWarnPct || 80,
    netUsedGb: node ? +(netUsed(node) / GB).toFixed(2) : 0,
    defaultCore: (node?.defaultCore ?? 'xray') as CoreType, xray: true, singbox: false, ddns: node?.ddns ?? false, firewall: !(node?.noFirewall ?? false),
    xrayAccessLog: node?.xrayAccessLog ?? false,
  })
  const { busy, run } = useAction()
  const ddnsOK = useFeature('ddns')
  const defaults = useCoreDefaults()
  const set = (k: string, v: unknown) => setF((x) => ({ ...x, [k]: v }))
  const save = () => run(async () => {
    const lat = f.lat.trim(), lng = f.lng.trim()
    if ((lat === '') !== (lng === '')) throw new Error(t('纬度和经度需同时填写或同时留空'))
    if (lat !== '' && (!(Math.abs(Number(lat)) <= 90) || !(Math.abs(Number(lng)) <= 180))) throw new Error(t('纬度应在 -90 到 90、经度应在 -180 到 180 之间'))
    const body: any = {
      lat: lat === '' ? null : Number(lat), lng: lng === '' ? null : Number(lng),
      name: isUserNode ? node!.name : f.name, address: f.address, domain: f.domain, region: f.region, flag: f.flag, trafficRate: Number(f.trafficRate), level: Number(f.level) || 0, line: f.line,
      labels: f.labels.split(/[,\s]+/).filter(Boolean), relayFor: isUserNode ? [] : relayFor, defaultCore: f.defaultCore, ddns: f.ddns, noFirewall: !f.firewall, xrayAccessLog: f.xrayAccessLog, sortOrder: node?.sortOrder ?? 0,
    }
    if (isUserNode) body.displayName = f.displayName
    else body.publicName = f.publicName
    const net: any = { limitGb: Number(f.netLimitGb) || 0, mode: f.netMode, resetDay: Number(f.netResetDay) || 0, warnPct: Number(f.netWarnPct) || 0 }
    if (node) {
      await put('/nodes/' + node.id, body)
      // Calibrate only when the figure was edited, so ongoing counting isn't overwritten.
      if (Number(f.netUsedGb) !== +(netUsed(node) / GB).toFixed(2)) net.usedGb = Number(f.netUsedGb) || 0
      await put(`/nodes/${node.id}/net`, net)
      onSaved()
    } else {
      // An empty version is resolved server-side to the configured default.
      body.cores = [f.xray && { type: 'xray', version: '' }, f.singbox && { type: 'singbox', version: '' }].filter(Boolean)
      if (!body.cores.length) throw new Error(t('至少选择一个内核'))
      if (!body.cores.find((c: any) => c.type === f.defaultCore)) body.defaultCore = body.cores[0].type
      const r = await post<{ command: string; node: Node }>('/nodes', body)
      if (net.limitGb > 0) await put(`/nodes/${r.node.id}/net`, net)
      onSaved({ cmd: r.command, nodeId: r.node.id })
    }
  }, node ? t('已保存') : t('节点已创建'))
  return (
    <Drawer title={node ? t('编辑节点') : t('添加节点')} onClose={onClose} footer={<>
      <GlassButton size="md" onClick={onClose}>{t('取消')}</GlassButton>
      <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !(isUserNode ? f.displayName.trim() : f.name)} onClick={save}>{node ? t('保存') : t('创建并生成安装命令')}</GlassButton>
    </>}>
      <div className="form-grid">
        <Field label={t('名称')} htmlFor="n-name"><GlassFieldInput id="n-name" value={isUserNode ? f.displayName : f.name} onChange={(e) => set(isUserNode ? 'displayName' : 'name', e.target.value)} placeholder="tokyo-1" /></Field>
        {!isUserNode && <Field label={t('公开名称')} htmlFor="n-publicname" hint={t('公开状态页的服务视图显示这个名字；留空则显示内部名称')}><GlassFieldInput id="n-publicname" value={f.publicName} onChange={(e) => set('publicName', e.target.value)} placeholder={t('如：东京 01')} /></Field>}
        <Field label={t('地区')} htmlFor="n-region"><GlassFieldInput id="n-region" value={f.region} onChange={(e) => set('region', e.target.value)} placeholder={t('东京')} /></Field>
        <Field label={t('公网地址')} htmlFor="n-addr" hint={t('没填节点域名时，订阅里客户端连接这个 IP 或域名；都留空则用 Agent 检测到的公网 IP')}><GlassFieldInput inputClassName="mono" id="n-addr" value={f.address} onChange={(e) => set('address', e.target.value)} placeholder="203.0.113.10" /></Field>
        <Field label={t('节点域名')} htmlFor="n-domain" hint={t('填了就优先用于订阅（客户端连这个域名），也用于 ACME 证书与 {node.domain}')}><GlassFieldInput inputClassName="mono" id="n-domain" value={f.domain} onChange={(e) => set('domain', e.target.value)} placeholder="jp1.example.com" /></Field>
        <Field label={t('国家代码')} htmlFor="n-flag" hint={t('如 JP，订阅显示旗帜')}><GlassFieldInput inputClassName="mono" id="n-flag" maxLength={2} value={f.flag} onChange={(e) => set('flag', e.target.value.toUpperCase())} /></Field>
        <Field label={t('线路')} htmlFor="n-line" hint={t('线路标签会跟在节点名后显示（面板与订阅）；可从常用值选，也可自由填写')}><GlassFieldInput id="n-line" list="line-presets" value={f.line} onChange={(e) => set('line', e.target.value)} placeholder={t('如 IEPL')} /><datalist id="line-presets">{LINE_PRESETS.map((x) => <option key={x} value={x} />)}</datalist></Field>
        <Field label={t('位置（纬度 / 经度）')} htmlFor="n-lat" hint={t('可选，用于节点地图；留空则按地区名或国家代码推算位置')}>
          <div className="row" style={{ flexWrap: 'nowrap' }}>
            <GlassFieldInput inputClassName="mono" id="n-lat" inputMode="decimal" placeholder="35.68" aria-label={t('纬度')} value={f.lat} onChange={(e) => set('lat', e.target.value)} />
            <GlassFieldInput inputClassName="mono" id="n-lng" inputMode="decimal" placeholder="139.76" aria-label={t('经度')} value={f.lng} onChange={(e) => set('lng', e.target.value)} />
          </div>
        </Field>
        <Field label={t('流量倍率')} htmlFor="n-rate" hint={t('结算时按倍率换算')}><GlassFieldInput inputClassName="mono" id="n-rate" type="number" step="0.1" min="0.1" value={f.trafficRate} onChange={(e) => set('trafficRate', e.target.value)} /></Field>
        <Field label={t('服务器月流量')} htmlFor="n-netlimit" hint={t('服务商给的流量额度，GB；0 = 不限。统计整台服务器网卡的收发，达到提醒阈值和超出时 Telegram 提醒')}><GlassFieldInput inputClassName="mono" id="n-netlimit" type="number" min="0" step="1" value={f.netLimitGb} onChange={(e) => set('netLimitGb', e.target.value)} /></Field>
        <Field label={t('计费方式')} htmlFor="n-netmode" hint={t('按服务商的统计规则选')}>
          <GlassSelectField id="n-netmode" value={f.netMode} onChange={(e) => set('netMode', e.target.value)}>
            <option value="sum">{t('上下行合计')}</option><option value="up">{t('只算上行（出站）')}</option><option value="down">{t('只算下行（入站）')}</option><option value="max">{t('上下行取较大值')}</option>
          </GlassSelectField>
        </Field>
        <Field label={t('每月重置日')} htmlFor="n-netreset" hint={t('1–31，月份没有这一天时按月底；0 = 不自动重置')}><GlassFieldInput inputClassName="mono" id="n-netreset" type="number" min="0" max="31" value={f.netResetDay} onChange={(e) => set('netResetDay', e.target.value)} /></Field>
        <Field label={t('提醒阈值（%）')} htmlFor="n-netwarn"><GlassFieldInput inputClassName="mono" id="n-netwarn" type="number" min="1" max="100" value={f.netWarnPct} onChange={(e) => set('netWarnPct', e.target.value)} /></Field>
        {node && <Field label={t('本周期已用（GB）')} htmlFor="n-netused" hint={t('面板统计：↓ {rx} · ↑ {tx}。面板从节点接入后才开始统计，可改成服务商后台显示的数值来校准', { rx: bytes(node.netRx), tx: bytes(node.netTx) })}>
          <div className="row" style={{ flexWrap: 'nowrap' }}>
            <GlassFieldInput inputClassName="mono" id="n-netused" type="number" min="0" step="0.01" value={f.netUsedGb} onChange={(e) => set('netUsedGb', e.target.value)} />
            <GlassButton size="sm" disabled={busy} onClick={() => run(async () => { await post(`/nodes/${node.id}/net-reset`); set('netUsedGb', 0) }, t('已清零本周期流量'))}>{t('清零')}</GlassButton>
          </div>
        </Field>}
        <Field label={t('节点等级')} htmlFor="n-level" hint={t('等级不低于它的用户分组可用此节点；0 = 不分级，只按分组 / 用户的单独授权')}><GlassFieldInput inputClassName="mono" id="n-level" type="number" min={0} max={99} value={f.level} onChange={(e) => set('level', e.target.value)} /></Field>
        <Field label={<>DDNS<ProTag on={ddnsOK} /></>} full hint={t('开启后 Agent 上报的公网 IP 变化时，自动更新「域名与 DDNS」中绑定到此节点的记录；地址为空时订阅使用上报的 IP')}>
          <label className="row small"><Switch label="DDNS" on={f.ddns} disabled={!ddnsOK && !f.ddns} onChange={(v) => set('ddns', v)} />{t('自动跟随节点公网 IP')}</label>
        </Field>
        <Field label={t('防火墙')} full hint={t('Agent 自动在节点的 ufw / firewalld / iptables 中放行入站端口，删除入站后收回；只关闭自己放行的端口，不动已有规则。云厂商的安全组（如 Oracle 安全列表、AWS 安全组）需在云控制台另行放行')}>
          <label className="row small"><Switch label={t('自动放行端口')} on={f.firewall} onChange={(v) => set('firewall', v)} />{t('自动放行入站端口')}</label>
        </Field>
        <Field label={t('Xray 访问日志')} full hint={t('P2P 形态检测的 Xray 数据源：开启后 Xray 把连接日志落盘到节点本地，Agent 尾读聚合（只上报计数，目标明细不出节点）。繁忙节点日志每天可达数 GB，超过 512MB 自动截断；关闭即删除日志。mihomo 与官方 sing-box 不需要此开关')}>
          <label className="row small"><Switch label={t('Xray 访问日志')} on={f.xrayAccessLog} onChange={(v) => set('xrayAccessLog', v)} />{t('用 access log 采集目标形态')}</label>
        </Field>
        {!isUserNode && <Field label={t('外部中转目标')} full>
          <div id="n-relay-hint" className="hint">{t('仅记录此节点在面板外配置的中转目标，补充面板管理的链路；不会配置转发，也不会据此将用户 IP 视为中转来源。最多选择 64 个节点。')}</div>
          <div className="pick-list" role="group" aria-label={t('外部中转目标')} aria-describedby="n-relay-hint">
            {relayTargets.map((target) => <label key={target.id} className="chk">
              <input type="checkbox" checked={relayFor.includes(target.id)} disabled={!relayFor.includes(target.id) && relayFor.length >= 64}
                onChange={(e) => setRelayFor((ids) => e.target.checked ? [...ids, target.id] : ids.filter((id) => id !== target.id))} />
              {target.name}<span className="small mute">{target.domain || target.address}</span>
            </label>)}
            {relayTargets.length === 0 && <div className="mute small">{t('没有其他可选节点')}</div>}
          </div>
        </Field>}
        <Field label={t('标签')} htmlFor="n-labels" full hint={t('逗号分隔；模板可绑定标签，新节点上线后自动套用')}><GlassFieldInput id="n-labels" value={f.labels} onChange={(e) => set('labels', e.target.value)} placeholder="asia, cn2" /></Field>
      </div>
      {!node && (
        <div className="field">
          <span className="lbl">{t('安装内核')}</span>
          <label className="chk"><input type="checkbox" checked={f.xray} onChange={(e) => set('xray', e.target.checked)} />Xray-core{defaults.xray ? ` v${defaults.xray}` : ''}</label>
          <label className="chk"><input type="checkbox" checked={f.singbox} onChange={(e) => set('singbox', e.target.checked)} />sing-box{defaults.singbox ? ` v${defaults.singbox}` : ''}</label>
        </div>
      )}
      <Field label={t('默认内核')} hint={t('两个内核都支持某组合时，新入站默认落到这里')}>
        <div className="seg">
          {(['xray', 'singbox'] as CoreType[]).map((c) => (
            <button key={c} type="button" className={'opt' + (f.defaultCore === c ? ' on' : '')} aria-pressed={f.defaultCore === c} onClick={() => set('defaultCore', c)}>{coreLabel[c]}</button>
          ))}
        </div>
      </Field>
    </Drawer>
  )
}

const coreHint: Record<string, string> = {
  xray: t('gRPC 热增删用户'), singbox: t('SIGHUP 重载'), hysteria: t('官方服务端 · 多入站 · HTTP 认证回调'),
  mihomo: t('listeners · 控制器热重载'), caddy: t('CDN 443 端口共享回源（按需自动安装）'), forwarder: t('L4 端口转发 · 中转链路'), gost: t('GOST 转发 · 隧道 / 限速 / 流量统计'),
  strongswan: t('IKEv2 / L2TP VPN · 自建二进制分发'),
  openvpn: t('OpenVPN · 自建二进制分发'),
  wireguard: t('WireGuard 组网 VPN · 内核模块优先 · 自建二进制兜底'),
}

export function CoreForm({ node, core, onClose, onSaved }: { node: Node; core?: Core; onClose: () => void; onSaved: () => void }) {
  const [type, setType] = useState<CoreType>(core?.type ?? (node.cores.find((c) => c.type === 'singbox') ? 'xray' : 'singbox'))
  const defaults = useCoreDefaults()
  const [version, setVersion] = useState(core?.version ?? '')
  useEffect(() => { if (!core && !version && defaults[type]) setVersion(defaults[type]) }, [defaults]) // eslint-disable-line react-hooks/exhaustive-deps
  const [isDefault, setDefault] = useState(core?.isDefault ?? false)
  const installed = core?.installedVersions ?? []
  const { busy, run } = useAction()
  return (
    <Modal title={core ? t('切换 {core} 版本', { core: coreLabel[core.type] }) : t('安装内核')} onClose={onClose} footer={<>
      <GlassButton size="md" onClick={onClose}>{t('取消')}</GlassButton>
      <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !version} onClick={() => run(async () => {
        await post(`/nodes/${node.id}/cores`, { type, version, isDefault })
        onSaved()
      }, t('已下发，下载和安装进度会显示在节点状态里'))}>{t('确定')}</GlassButton>
    </>}>
      {!core && (
        <Field label={t('内核')}>
          <div className="seg">
            {(['xray', 'singbox', 'hysteria', 'mihomo', 'caddy', 'forwarder', 'gost', 'strongswan', 'openvpn', 'wireguard'] as CoreType[]).map((c) => (
              <button key={c} type="button" className={'opt' + (type === c ? ' on' : '')}
                onClick={() => { setType(c); setVersion(defaults[c] ?? '') }}>
                {coreLabel[c]}<small>{coreHint[c]}</small>
              </button>
            ))}
          </div>
        </Field>
      )}
      <>
        <VersionPicker type={type} value={version} onChange={setVersion} current={core?.version} installed={installed}
          hint={installed.length ? t('已安装：{list}（切回旧版本可秒级回滚）', { list: installed.join(t('、')) }) : undefined} />
        {type === 'strongswan' && (
          <div className="note">{t('strongSwan 自建版本从 GitHub 下载安装（charon 与 swanctl 同版本配套）；自建版本装不上时自动回退节点系统包。也可以填 system 直接使用节点系统包（Debian / Ubuntu 由 Agent 自动 apt 安装）。装好前节点不会广告 IKEv2 能力，VPN 入站不会下发。注意：L2TP 的附属程序 xl2tpd / pppd 仍为节点系统包（Debian / Ubuntu 由 Agent 随 strongSwan 一并 apt 安装），节点上没有它们时不会广告 L2TP 能力。')}</div>
        )}
        {type === 'openvpn' && (
          <div className="note">{t('OpenVPN 自建版本从 GitHub 下载安装；自建版本装不上时自动回退节点系统包。也可以填 system 直接使用节点系统包（Debian / Ubuntu 由 Agent 自动 apt 安装）。节点需要有 /dev/net/tun（KVM/独服没问题，OpenVZ/LXC 需宿主机放行 tun）。装好前节点不会广告 OpenVPN 能力，入站不会下发。')}</div>
        )}
        {type === 'wireguard' && (
          <div className="note">{t('WireGuard 数据面优先用节点内核模块，不需要下载二进制；内核无模块时才下载自建 wireguard-go 兜底（需要 /dev/net/tun）。也可以填 system 只用系统数据面（内核模块或系统自带 wireguard-go）。自建版本装不上时自动改用系统数据面；两种数据面都不可用时节点不会广告 WireGuard 能力，组网入站不会下发。')}</div>
        )}
        <label className="chk"><input type="checkbox" checked={isDefault} onChange={(e) => setDefault(e.target.checked)} />{t('设为节点默认内核')}</label>
      </>
    </Modal>
  )
}

export default function Nodes() {
  const { nodes, refresh } = useNodes()
  const { scoped, role } = useScope() // Telegram node operator: view, sync, rollback, restart only
  const member = role === 'member' // registered user: own nodes, plus the batch-2 write UI
  const [memberForm, setMemberForm] = useState<Node | 'new' | null>(null)
  const [params, setParams] = useSearchParams()
  const [ownerFilter, setOwnerFilter] = useState(() => params.get('owner') ?? '')
  useEffect(() => { const v = params.get('owner'); if (v !== null) setOwnerFilter(v) }, [params])
  // Full admins get two tabs — own fleet and user-hosted nodes — instead
  // of one mixed list. Scoped operators and members keep the single
  // combined list they have always had. A /nodes?owner=… link (from the
  // user list) lands on the tab that contains those nodes.
  const adminView = !scoped && !member
  const [nodeTab, setNodeTab] = useState<'own' | 'user'>('own')
  useEffect(() => { if (adminView && ownerFilter) setNodeTab(ownerFilter === 'admin' ? 'own' : 'user') }, [adminView, ownerFilter])
  const ownNodes = nodes.filter((n) => !n.ownerId)
  const userNodes = nodes.filter((n) => !!n.ownerId)
  const pendingUser = userNodes.filter((n) => n.reviewState === 'pending').length
  const tabNodes = adminView ? (nodeTab === 'own' ? ownNodes : userNodes) : nodes
  const [selId, setSelId] = useState<string | null>(params.get('id'))
  const [browserOpen, setBrowserOpen] = useState(true)
  const [editing, setEditing] = useState<Node | 'new' | null>(params.get('new') ? 'new' : null)
  const [install, setInstall] = useState<Install | null>(null)
  const [coreForm, setCoreForm] = useState<{ core?: Core } | null>(null)
  const [preview, setPreview] = useState<{ title: string; text: string } | null>(null)
  const toast = useToast()
  const confirm = useConfirm()
  const { busy, run } = useAction()
  const sel = useMemo(() => selId ? nodes.find((n) => n.id === selId) : nodes[0], [nodes, selId])
  const caps = useLoad((signal) => (sel ? get<CapSet[]>('/capabilities?node=' + sel.id, signal) : Promise.resolve([])), [sel?.id, sel?.cores.map((c) => c.version).join()])
  const revs = useLoad((signal) => (sel ? get<Revision[]>(`/nodes/${sel.id}/revisions`, signal) : Promise.resolve([])), [sel?.id, sel?.desiredRev, sel?.appliedRev])

  useEffect(() => {
    setSelId(params.get('id'))
    // Back to the unselected URL restores the overview, including small fleets.
    if (!params.get('id')) setBrowserOpen(true)
  }, [params])
  // Pin the initial node too: a heartbeat that reorders the list must not
  // silently move the detail actions to a different node.
  useEffect(() => { if (!selId && nodes[0]) setSelId(nodes[0].id) }, [nodes, selId])
  useEffect(() => { if (params.get('new')) { const next = new URLSearchParams(params); next.delete('new'); setParams(next, { replace: true }) } }, [params, setParams])
  const selectNode = (node: Node) => {
    setSelId(node.id)
    const next = new URLSearchParams(params); next.set('id', node.id); setParams(next)
    setBrowserOpen(false)
    requestAnimationFrame(() => {
      const heading = document.getElementById('node-detail-title')
      heading?.focus({ preventScroll: true }); heading?.scrollIntoView({ block: 'start' })
    })
  }

  // Per-node traffic, refreshed every 10 s.
  const traffic = useLoad((signal) => get<Record<string, NodeTraffic>>('/stats/nodes', signal).catch(() => ({} as Record<string, NodeTraffic>)))
  usePoll(traffic.reload, 10000)
  const latest = useLoad((signal) => (scoped ? Promise.resolve({} as Record<string, string>) : get<Record<string, string>>('/core-latest', signal)).catch(() => ({} as Record<string, string>)))
  const [batchCore, setBatchCore] = useState(false)
  // Agent upgrades: nodes whose agent differs from the panel version.
  const info = useLoad((signal) => (scoped ? Promise.resolve({ version: '' }) : get<{ version: string }>('/info', signal)))
  const panelVer = info.data?.version ?? ''
  const vnorm = (v: string) => v.replace(/^v/, '')
  const outdated = (n: Node) => !!panelVer && panelVer !== 'dev' && n.status === 'online' && !!n.agentVersion && vnorm(n.agentVersion) !== vnorm(panelVer)
  const outdatedNodes = nodes.filter(outdated)
  const [upgrading, setUpgrading] = useState<Record<string, boolean>>({})
  const upgradeOne = async (n: Node) => {
    if (!(await confirm(t('把 {node} 的 Agent 从 v{from} 升级到 v{to}？', { node: n.name, from: vnorm(n.agentVersion), to: vnorm(panelVer) }) + '\n' + t('升级时内核会重启，节点上的连接会中断几秒。')))) return
    setUpgrading((x) => ({ ...x, [n.id]: true }))
    // The upgrade runs as a rollout in the background; the call only starts
    // it, so the toast says so and the rollout panel shows the progress.
    const r = await run(() => post(`/nodes/${n.id}/upgrade-agent`), t('已开始升级 {node}，进度见页面顶部', { node: n.name }))
    setUpgrading((x) => ({ ...x, [n.id]: false }))
    if (r !== undefined) { setRolloutTick((x) => x + 1); refresh() }
  }
  // Whole-host reboot: the agent acks once the reboot is scheduled (it
  // fires seconds later), so the toast says "scheduled" — the node going
  // offline and coming back is the real completion signal.
  const rebootHost = async (n: Node) => {
    if (!(await confirm(t('重启服务器 {name}？', { name: nodeDisplayName(n) }) + '\n' + t('整机重启：该服务器上的全部内核与连接将中断，节点会离线数分钟，重启完成后自动恢复。'), { danger: true, ok: t('重启服务器') }))) return
    run(() => post(`/nodes/${n.id}/reboot`), t('已安排重启，节点即将离线'))
  }
  const [upgradeAll, setUpgradeAll] = useState(false)
  const [rolloutTick, setRolloutTick] = useState(0)

  const showInstall = (n: Node) => run(async () => {
    const r = await post<{ command: string }>(`/nodes/${n.id}/install-token`)
    setInstall({ cmd: r.command, nodeId: n.id })
  })

  // A member re-viewing the install command on an unenrolled node just
  // re-mints the token; on an enrolled node the same endpoint resets
  // access (certificate revoked), so that case confirms first.
  const memberInstall = async (n: Node) => {
    if (n.agentVersion && !(await confirm(t('该节点已接入。重新生成安装命令将吊销当前证书，节点会断开，需在服务器上重新执行新命令。'), { danger: true, ok: t('重置并生成') }))) return
    showInstall(n)
  }
  const memberDelete = async (n: Node) => {
    if (!(await confirm(t('删除节点 {name} 及其所有入站？此操作不可恢复。', { name: nodeDisplayName(n) }), { danger: true, ok: t('删除') }))) return
    run(async () => {
      await del('/nodes/' + n.id)
      setSelId(null)
      const next = new URLSearchParams(params); next.delete('id'); setParams(next, { replace: true }); setBrowserOpen(true)
      refresh()
    }, t('已删除'))
  }

  // Review a user-brought node (batch 1 endpoint). Rejecting revokes the
  // node's certificate, so it asks first; failures surface via run's toast.
  const review = async (n: Node, action: NodeReviewAction) => {
    if (action === 'reject' && !(await confirm(t('拒绝 {name} 的接入？将吊销其证书，节点立即断开，用户可删除后重新申请。', { name: nodeDisplayName(n) }), { danger: true, ok: t('拒绝') }))) return
    if (action === 'suspend' && !(await confirm(t('停用 {name}？将退回待审批状态，配置立即停止下发，重新批准后恢复。', { name: nodeDisplayName(n) }), { ok: t('停用') }))) return
    run(async () => { await post(`/nodes/${n.id}/review`, { action }); refresh() },
      action === 'approve' ? t('已批准，开始下发配置') : action === 'reject' ? t('已拒绝，证书已吊销') : t('已停用，退回待审批'))
  }

  return (
    <>
      <PageHeader title={scoped ? t('我的节点') : t('节点与内核')} sub={member ? t('管理你自己的服务器：添加节点、查看状态、管理入站') : scoped ? t('仅显示分配给你的节点，可查看状态、强制同步、回滚与重启内核') : t('集中查看节点状态、资源和配置下发进度')}>
        {member && <GlassButton size="md" material="tinted" onClick={() => setMemberForm('new')}>+ {t('添加节点')}</GlassButton>}
        {!scoped && <>
          {outdatedNodes.length > 0 && (
            <GlassButton size="md" disabled={busy} onClick={() => setUpgradeAll(true)}>
              <span className="badge-dot" />{t('升级全部 Agent（{n}）', { n: outdatedNodes.length })}
            </GlassButton>
          )}
          {nodes.some((n) => n.cores.length > 0) && <GlassButton size="md" onClick={() => setBatchCore(true)}>{t('批量升级内核')}</GlassButton>}
          <GlassButton size="md" material="tinted" onClick={() => setEditing('new')}>+ {t('添加节点')}</GlassButton>
        </>}
      </PageHeader>
      {!scoped && <RolloutPanel nodes={nodes} refresh={rolloutTick} />}
      {nodes.length === 0 ? <div className="card"><Empty>{member ? t('你还没有自己的节点。点击「添加节点」生成一行安装命令，在你的服务器上执行即可接入。') : scoped ? t('没有分配给你的节点，请联系超级管理员。') : <>{t('还没有节点。')}{t('点击「添加节点」生成一行安装命令，在服务器上执行即可接入。')}</>}</Empty></div> : (
        <>
          {adminView && (
            <div className="tabs" role="tablist" aria-label={t('节点归属')} style={{ marginBottom: 14 }}>
              <button type="button" role="tab" aria-selected={nodeTab === 'own'} className={'tab' + (nodeTab === 'own' ? ' on' : '')} onClick={() => setNodeTab('own')}>{t('自有节点')}<span className="chip-n">{ownNodes.length}</span></button>
              <button type="button" role="tab" aria-selected={nodeTab === 'user'} className={'tab' + (nodeTab === 'user' ? ' on' : '')} onClick={() => setNodeTab('user')}>{t('用户托管')}<span className="chip-n">{userNodes.length}</span>{pendingUser > 0 && <span className="tag warn" style={{ marginLeft: 6 }}>{t('待审批 {n}', { n: pendingUser })}</span>}</button>
            </div>
          )}
          <NodeBrowser key={adminView ? nodeTab : 'all'} nodes={tabNodes} selected={sel} traffic={traffic.data} open={browserOpen} onOpen={setBrowserOpen} onSelect={selectNode}
            variant={adminView ? nodeTab : 'all'} emptyText={adminView ? (nodeTab === 'own' ? t('暂无自有节点') : t('暂无用户托管节点')) : undefined}
            owner={ownerFilter} onOwnerChange={setOwnerFilter} onReview={scoped ? undefined : review}
            badge={(n) => upgrading[n.id] ? <span className="tag info-tag">{t('升级中…')}</span> : outdated(n) ? <span className="tag warn">{t('可升级')}</span> : null} />
          {selId && !sel && <div className="note warn" role="status">{t('所选节点已不存在，请重新选择节点')}</div>}
          {sel && (
            <>
              <section className="card">
                <div className="node-detail-heading"><h2 id="node-detail-title" tabIndex={-1}><CountryFlag code={sel.flag} /> <FlagText>{nodeDisplayName(sel)}</FlagText></h2>{sel.line && <span className="tag">{sel.line}</span>}<span className="small mute">{t('当前节点')}</span>{sel.ownerId && <span className="small mute">{t('归属')} {sel.ownerName || sel.ownerId}</span>}<NodeReviewBadge n={sel} />{!browserOpen && <GlassButton size="sm" onClick={() => {
                  setBrowserOpen(true)
                  requestAnimationFrame(() => {
                    document.getElementById('node-browser')?.scrollIntoView({ block: 'start' })
                    const search = document.querySelector<HTMLInputElement>('#node-browser input[type="search"]')
                    const selected = document.querySelector<HTMLElement>('#node-browser .ncard[aria-pressed="true"], #node-browser .node-list-select[aria-pressed="true"]')
                    const first = document.querySelector<HTMLElement>('#node-browser .ncard, #node-browser .node-list-select')
                    const target = search?.getClientRects().length ? search : selected ?? first
                    target?.focus({ preventScroll: true })
                  })
                }}>{t('切换节点')}</GlassButton>}</div>
                <div className="sync">
                  <div><span className="sub" style={{ margin: 0 }}>Agent</span><div className="mono">{sel.agentVersion ? 'v' + vnorm(sel.agentVersion) : t('未接入')}
                    {outdated(sel) && <span className="small" style={{ color: 'var(--warn)', marginLeft: 6 }}>→ v{vnorm(panelVer)}</span>}</div></div>
                  <div><span className="sub" style={{ margin: 0 }}>{t('期望 / 已应用版本')}</span><div className="mono" style={sel.appliedRev < sel.desiredRev ? { color: 'var(--warn)' } : undefined}>rev {sel.desiredRev} / rev {sel.appliedRev}{sel.appliedRev === sel.desiredRev && sel.desiredRev ? ' ✓' : ''}</div></div>
                  <div><span className="sub" style={{ margin: 0 }}>{t('最后心跳')}</span><div className="mono">{ago(sel.lastSeen)}</div></div>
                  <div><span className="sub" style={{ margin: 0 }}>{t('公网 IP')}{sel.ddns ? ' · DDNS' : ''}</span><div className="mono">{[sel.publicIpv4, sel.publicIpv6].filter(Boolean).join(' / ') || '—'}</div></div>
                  <div><span className="sub" style={{ margin: 0 }}>{t('用户流量 今日 / 30 天')}</span><div className="mono">{(() => {
                    const t = traffic.data?.[sel.id]
                    return t ? `↑ ${bytes(t.todayUp)} ↓ ${bytes(t.todayDown)} / ↑ ${bytes(t.monthUp)} ↓ ${bytes(t.monthDown)}` : '—'
                  })()}</div></div>
                  <div title={t('内核按入站统计的原始字节（不含倍率，可在仪表盘「流量统计」中重置）')}><span className="sub" style={{ margin: 0 }}>{t('入站累计')}</span><div className="mono">{(() => {
                    const t = traffic.data?.[sel.id]
                    return t ? `↑ ${bytes(t.rawUp)} ↓ ${bytes(t.rawDown)}` : '—'
                  })()}</div></div>
                  {!!(sel.netLimit || netUsed(sel)) && <div className="node-selected-net"><NetUsage n={sel} /></div>}
                  <div><span className="sub" style={{ margin: 0 }}>{t('系统')}</span><div className="mono">{sel.connected ? t('CPU {cpu}% · 内存 {mem}% · 运行 {up}', { cpu: sel.system.cpu, mem: sel.system.mem, up: uptime(sel.system.uptime) }) : '—'}</div></div>
                  <div className="row" style={{ marginLeft: 'auto' }}>
                    {!scoped && outdated(sel) && (
                      <GlassButton size="sm" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || upgrading[sel.id]} onClick={() => upgradeOne(sel)}>
                        {upgrading[sel.id] ? <><span className="spinner" />{t('升级中…')}</> : t('升级 Agent')}
                      </GlassButton>
                    )}
                    <GlassButton size="sm" disabled={busy || !!sel.progress?.active} title={sel.progress?.active ? t('节点正在处理上一项操作，请等它完成') : undefined}
                      onClick={() => run(() => post(`/nodes/${sel.id}/sync`), t('已下发，节点正在应用'))}>{t('强制同步')}</GlassButton>
                    <GlassButton size="sm" disabled={busy} onClick={async () => {
                      if (await confirm(t('回滚到上一个成功应用的配置版本？'))) run(() => post(`/nodes/${sel.id}/rollback`, {}), t('已回滚'))
                    }}>{t('回滚到上一版')}</GlassButton>
                    {!scoped && <GlassButton size="sm" danger disabled={busy || !sel.connected} title={!sel.connected ? t('节点离线，无法重启') : undefined} onClick={() => rebootHost(sel)}>{t('重启服务器')}</GlassButton>}
                    {member && <GlassButton size="sm" onClick={() => setMemberForm(sel)}>{t('编辑')}</GlassButton>}
                    {member && <GlassButton size="sm" disabled={busy} onClick={() => memberInstall(sel)}>{t('安装命令')}</GlassButton>}
                    {member && <GlassButton size="sm" danger disabled={busy} onClick={() => memberDelete(sel)}>{t('删除节点')}</GlassButton>}
                    {!scoped && sel.ownerId && sel.reviewState === 'pending' && <><GlassButton size="sm" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy} onClick={() => review(sel, 'approve')}>{t('批准')}</GlassButton><GlassButton size="sm" danger disabled={busy} onClick={() => review(sel, 'reject')}>{t('拒绝')}</GlassButton></>}
                    {!scoped && sel.ownerId && sel.reviewState === 'approved' && <GlassButton size="sm" disabled={busy} onClick={() => review(sel, 'suspend')}>{t('停用')}</GlassButton>}
                    {!scoped && <GlassButton size="sm" onClick={() => showInstall(sel)}>{t('安装命令')}</GlassButton>}
                    {!scoped && <GlassButton size="sm" onClick={() => setEditing(sel)}>{t('编辑')}</GlassButton>}
                  </div>
                </div>
                {(sel.progress || (sel.connected && sel.appliedRev < sel.desiredRev && sel.status !== 'error')) && <div style={{ marginTop: 12 }}><NodeActivity n={sel} /></div>}
                {sel.lastError && !sel.progress?.active && !sel.progress?.error && <div className="note bad" style={{ marginTop: 12 }}>{t('最近一次下发失败：')}{sel.lastError}</div>}
              </section>
              <NetCollectionHealth health={sel.netHealth} onRefresh={refresh} />
              <section className="card"><TrafficChart query={'node=' + sel.id} title={t('节点用户流量')} /></section>
              <section className="card"><NodeMetrics nodeId={sel.id} /></section>
              {member && <MemberCores key={'cores-' + sel.id} node={sel} />}
              {member && <MemberInbounds key={sel.id} node={sel} />}
              {!scoped && <NodeExternalMetrics nodeId={sel.id} />}
              {!scoped && <NodeNetworkTools key={sel.id} node={sel} />}
              {!scoped && <NodeUnlockCard key={'unlock-' + sel.id} node={sel} />}
              {!scoped && <NodeGameCard key={'game-' + sel.id} node={sel} />}
              {!scoped && <NodeLineAccessCard key={'line-' + sel.id} node={sel} />}
              {!scoped && <NodeProvider nodeId={sel.id} onSynced={refresh} />}
              {!scoped && <LimitedUsers nodeId={sel.id} />}
              <h2>{t('内核')}</h2>
              <div className="grid g2">
                {sel.cores.map((c) => {
                  const cap = caps.data?.find((x) => x.core === c.type)
                  const running = c.status === 'running'
                  const working = !!sel.progress?.active && sel.progress.stage.includes(c.type)
                  // The card itself carries the node's live activity while
                  // this core is the one being installed or switched (and
                  // when that attempt just failed, so the error is visible
                  // here too). The node-level activity bar sits several
                  // cards above the core section; without this the card
                  // only ever showed the status pill and there was no
                  // download progress anywhere near the install button.
                  // Before the agent's first step lands, fall back to the
                  // waiting state NodeActivity renders for a pending rev.
                  const showActivity = sel.progress && sel.progress.stage.includes(c.type)
                    ? sel.progress.active || !!sel.progress.error
                    : coreInstalling(c, sel) && sel.connected && sel.appliedRev < sel.desiredRev && !sel.progress?.active
                  return (
                    <article key={c.id} className="core">
                      <div className="row" style={{ justifyContent: 'space-between' }}>
                        <div className="cname"><span className="swatch" style={{ background: coreColor[c.type] }} />{coreLabel[c.type]}{c.isDefault && <span className="tag">{t('默认')}</span>}{c.destStats && <span className="tag">{t('目标统计')}</span>}</div>
                        <span className={'st ' + (working ? 'warn' : running ? 'ok' : coreInstalling(c, sel) ? 'warn' : 'off')}>{working ? t('处理中…') : running ? '● ' + t('运行中') : coreInstalling(c, sel) ? t('安装中') : c.inbounds ? t('已停止') : t('空闲')}</span>
                      </div>
                      {showActivity && <div style={{ marginTop: 8 }}><NodeActivity n={sel} compact /></div>}
                      <div className="meta">
                        <div><span>{t('版本')}</span>{scoped ? <span className="mono" style={{ color: 'var(--ink)', fontSize: 13 }}>v{c.version}</span> : <button className="link mono" type="button" onClick={() => setCoreForm({ core: c })}>v{c.version}</button>}
                          {c.runningVersion && c.runningVersion !== c.version && <div className="small" style={{ color: 'var(--warn)' }}>{t('切换中 · 运行 v{v}', { v: c.runningVersion })}</div>}</div>
                        <div><span>{t('入站')}</span><span className="mono" style={{ color: 'var(--ink)', fontSize: 13 }}>{c.inbounds}</span></div>
                        <div><span>{t('运行时长')}</span><span className="mono" style={{ color: 'var(--ink)', fontSize: 13 }}>{running && c.startedAt ? ago(c.startedAt).replace(/\s*(?:\u524d|ago)$/, '') : '—'}</span></div>
                      </div>
                      <div className="caps">{capsSummary(cap).map((x) => <span key={x} className="tag">{x}</span>)}</div>
                      <div className="sub" style={{ margin: 0 }}>{t('用户变更：')}{cap?.hotUsers ? (c.type === 'xray' ? t('gRPC 热更新，不中断连接') : t('HTTP 认证回调，无需重载')) : c.type === 'singbox' ? t('SIGHUP 重载') : t('重启进程')}</div>
                      {c.error && <div className="note bad">{c.error}</div>}
                      {(sel.dispatchBlocks ?? []).filter((b) => b.core === c.type).map((b) => (
                        <div key={b.inboundId} className="note warn">{t('入站 {tag} 未下发：{reason}', { tag: b.tag, reason: dispatchBlockText(b.block) })}</div>
                      ))}
                      <TrafficMeterHealth core={c} connected={sel.connected} />
                      {c.noUserTraffic && <div className="note warn">{t('官方版 sing-box 不能按用户统计流量（只统计入站总量）。Polaris 构建的同版本发布后，重启 Agent 或切换版本即自动替换。')}</div>}
                      {!scoped && (() => {
                        const lv = latest.data?.[c.type]
                        const canUp = lv && versionLess(c.version, lv)
                        const canBack = c.prevVersion && c.prevVersion !== c.version
                        if (!canUp && !canBack) return null
                        return (
                          <div className="core-ver">
                            {canUp && <span className="small">{t('新版本')} <b className="mono">v{lv}</b></span>}
                            {canUp && <GlassButton size="sm" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !!sel.progress?.active} onClick={async () => {
                              if (await confirm(t('把 {node} 的 {core} 从 v{from} 升级到 v{to}？', { node: sel.name, core: coreLabel[c.type], from: c.version, to: lv }) + '\n' + t('新版本启动失败会自动回退；升级期间该内核的连接会中断几秒。')))
                                run(async () => { await post(`/nodes/${sel.id}/cores`, { type: c.type, version: lv, isDefault: c.isDefault }); refresh() }, t('已下发升级，进度见上方节点状态'))
                            }}>{t('升级')}</GlassButton>}
                            {canBack && <GlassButton size="sm" disabled={busy || !!sel.progress?.active} onClick={async () => {
                              if (await confirm(t('把 {core} 回退到 v{v}？（旧版本已在节点上，秒级切换）', { core: coreLabel[c.type], v: c.prevVersion })))
                                run(async () => { await post(`/cores/${c.id}/rollback`); refresh() }, t('已回退到 v{v}', { v: c.prevVersion }))
                            }}>{t('回退到 v{v}', { v: c.prevVersion })}</GlassButton>}
                          </div>
                        )
                      })()}
                      <div className="row">
                        <GlassButton size="sm" disabled={!sel.connected} onClick={() => run(() => post(`/cores/${c.id}/restart`), t('已重启'))}>{t('重启')}</GlassButton>
                        {!scoped && <GlassButton size="sm" onClick={() => run(async () => {
                          const r = await get<{ config: string }>(`/nodes/${sel.id}/render?core=${c.type}`)
                          setPreview({ title: t('{core} 原生配置', { core: coreLabel[c.type] }), text: r.config })
                        })}>{t('查看原生配置')}</GlassButton>}
                        <GlassButton size="sm" disabled={!sel.connected} onClick={() => run(async () => {
                          const r = await get<{ logs: string; error: string }>(`/cores/${c.id}/logs?lines=300`)
                          setPreview({ title: t('{core} 日志', { core: coreLabel[c.type] }), text: r.logs || r.error || t('（暂无日志）') })
                        })}>{t('日志')}</GlassButton>
                        {!scoped && c.type === 'xray' && (
                          <GlassButton size="sm" disabled={!sel.connected} title={t('立即下载设置中配置的 .dat 文件并重载 Xray')} onClick={() => run(async () => {
                            const r = await post<{ output: string }>(`/nodes/${sel.id}/geodata-update`, {})
                            setPreview({ title: t('更新 Geo 文件'), text: r.output || t('完成') })
                          })}>{t('更新 Geo 文件')}</GlassButton>
                        )}
                        {!scoped && <GlassButton size="sm" danger onClick={async () => {
                          if (await confirm(t('卸载 {core}？仍承载入站时会被拒绝。', { core: coreLabel[c.type] }), { danger: true })) run(async () => { await del('/cores/' + c.id); refresh() }, t('已卸载'))
                        }}>{t('卸载')}</GlassButton>}
                      </div>
                    </article>
                  )
                })}
                {!scoped && <article className="core add">
                  <div className="cname" style={{ fontSize: 15 }}>{t('安装更多内核')}</div>
                  <div className="sub" style={{ margin: 0 }}>{t('sing-box · Hysteria2 官方服务端 · mihomo · Caddy 回源 · realm 转发')}</div>
                  <GlassButton size="sm" style={{ marginTop: 8 }} onClick={() => setCoreForm({})}>{t('选择内核与版本')}</GlassButton>
                </article>}
                {!scoped && <NodeUsers node={sel} />}
                <div className="card flush" style={{ gridColumn: '1 / -1' }}>
                  <div className="ctitle" style={{ padding: '12px 16px 4px' }}><span>{t('配置版本历史')}</span><span className="sub" style={{ margin: 0 }}>{t('下发方式：hot = 热更新，reload = 重载')}</span></div>
                  <div className="scroll">
                    <table>
                      <thead><tr><th>{t('版本')}</th><th>{t('原因')}</th><th>{t('状态')}</th><th>{t('方式')}</th><th>{t('时间')}</th><th></th></tr></thead>
                      <tbody>
                        {(revs.data ?? []).slice(0, 12).map((r) => (
                          <tr key={r.id}>
                            <td className="mono">rev {r.rev}</td>
                            <td style={{ whiteSpace: 'normal', maxWidth: 360 }}>{r.reason}{r.error && <div className="small" style={{ color: 'var(--bad)' }}>{r.error}</div>}</td>
                            <td><span className={'st ' + (r.status === 'applied' ? 'ok' : r.status === 'failed' ? 'bad' : 'warn')}>{r.status === 'applied' ? t('已应用') : r.status === 'failed' ? t('失败') : t('待应用')}</span></td>
                            <td className="mono">{r.method || '—'}</td>
                            <td className="mono">{datetime(r.createdAt)}</td>
                            <td>{r.status === 'applied' && r.rev !== sel.appliedRev && (
                              <button className="link" type="button" onClick={async () => {
                                if (await confirm(t('回滚到 rev {rev}？', { rev: r.rev }))) run(() => post(`/nodes/${sel.id}/rollback`, { rev: r.rev }), t('已回滚'))
                              }}>{t('回滚到此版')}</button>
                            )}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                </div>
              </div>
              {!scoped && <div className="row">
                <GlassButton size="sm" danger onClick={async () => {
                  if (await confirm(t('吊销 {node} 的客户端证书？Agent 将无法再连接，需重新安装。', { node: sel.name }), { danger: true, ok: t('吊销') }))
                    run(() => post(`/nodes/${sel.id}/revoke`), t('已吊销'))
                }}>{t('吊销证书')}</GlassButton>
                <GlassButton size="sm" danger onClick={async () => {
                  if (await confirm(t('删除节点 {node} 及其所有入站？此操作不可恢复。', { node: sel.name }), { danger: true, ok: t('删除') }))
                    run(async () => { await del('/nodes/' + sel.id); setSelId(null); const next = new URLSearchParams(params); next.delete('id'); setParams(next, { replace: true }); setBrowserOpen(true); refresh() }, t('已删除'))
                }}>{t('删除节点')}</GlassButton>
              </div>}
            </>
          )}
        </>
      )}
      {editing && <NodeForm node={editing === 'new' ? undefined : editing} onClose={() => setEditing(null)} onSaved={(i) => { setEditing(null); refresh(); if (i) setInstall(i) }} />}
      {memberForm && <MemberNodeForm node={memberForm === 'new' ? undefined : memberForm} onClose={() => setMemberForm(null)} onSaved={(i) => { setMemberForm(null); refresh(); if (i) setInstall(i) }} />}
      {coreForm && sel && <CoreForm node={sel} core={coreForm.core} onClose={() => setCoreForm(null)} onSaved={() => { setCoreForm(null); refresh() }} />}
      {batchCore && <BatchCoreUpgrade nodes={nodes} latest={latest.data ?? {}} onClose={() => setBatchCore(false)} onDone={() => { setBatchCore(false); setRolloutTick((x) => x + 1); refresh() }} />}
      {upgradeAll && <UpgradeAgentsModal count={outdatedNodes.length} version={vnorm(panelVer)} onClose={() => setUpgradeAll(false)} onDone={() => { setUpgradeAll(false); setRolloutTick((x) => x + 1); refresh() }} />}
      {install && <InstallModal install={install} node={nodes.find((n) => n.id === install.nodeId)} onClose={() => setInstall(null)} />}
      {preview && (
        <Modal title={preview.title} onClose={() => setPreview(null)} wide footer={<GlassButton size="md" onClick={() => { copyText(preview.text).then(() => toast(t('已复制')), () => toast(t('复制失败，请手动选择'), true)) }}>{t('复制')}</GlassButton>}>
          <div className="code">{preview.text}</div>
        </Modal>
      )}
    </>
  )
}
