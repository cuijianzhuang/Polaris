// Capability-driven editor for protocol × transport × security. Options a core
// cannot serve are greyed out; the matrix comes from GET /capabilities.
import type { CapSet, Certificate, CoreType, Protocol, ProtocolSpec, Security, SecuritySpec, SniffSpec, Transport, TransportSpec } from '../types'
import { coreLabel, protoLabel, secLabel, transLabel } from '../format'
import { Field, Switch, TagInput, fromLines, useLoad } from './ui'
import { get } from '../api'
import { useEffect, useState } from 'react'
import { ECHField, RealityAdvanced, RealityScanner, SniffExtras, TestSeed, VlessEncryption, hasFeature } from './XrayExtras'
import InboundPresetBar from './InboundPresets'
import { t } from '../i18n'
import SnellOwner from './SnellOwner'
import {GlassButton, GlassFieldInput, GlassSelectField} from './glass'

// OVPNGroupRulesInput edits the directional group rules as one
// "from -> to" line per rule. The raw text lives in local state so
// half-typed lines survive re-renders; only complete lines are
// parsed up into the draft.
function OVPNGroupRulesInput({ rules, onRules }: { rules: { from: string; to: string }[]; onRules: (rs: { from: string; to: string }[]) => void }) {
  const render = (rs: { from: string; to: string }[]) => rs.map((r) => `${r.from} -> ${r.to}`).join('\n')
  const parse = (text: string) => text.split('\n').map((x) => x.split('->').map((y) => y.trim())).filter((x) => x.length === 2 && x[0] && x[1]).map((x) => ({ from: x[0], to: x[1] }))
  const [text, setText] = useState(() => render(rules))
  useEffect(() => {
    // External change (another inbound loaded): adopt it. While the
    // admin types, parse(text) tracks rules and this is a no-op.
    if (render(parse(text)) !== render(rules) && render(rules) !== text) setText(render(rules))
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [rules])
  return <textarea id="f-ovpn-group-rules" className="input mono" rows={3} value={text} onChange={(e) => { setText(e.target.value); onRules(parse(e.target.value)) }} placeholder={'staff -> guests'} />
}

type WGGroupRulesValue = { groups: { name: string; members: string[] }[]; allow: { a: string; b: string }[] }

// WGGroupRulesEditor edits a WireGuard inbound's graded inter-client
// groups (batch 3): named groups of panel users plus undirected
// allow pairs between groups. Membership is a partition — adding a
// user to a group moves them out of whichever group held them.
// Member search is server-side (/users?q=), so large user bases
// never render in full; existing members resolve their names lazily
// through GET /users/:id. Emitting zero groups clears the field
// (undefined), which is the model's "no grading" state.
function WGGroupRulesEditor({ value, onChange }: { value?: WGGroupRulesValue; onChange: (v: WGGroupRulesValue | undefined) => void }) {
  const groups = value?.groups ?? []
  const allow = value?.allow ?? []
  const [newGroup, setNewGroup] = useState('')
  const [names, setNames] = useState<Record<string, string>>({})
  const [q, setQ] = useState('')
  const [target, setTarget] = useState('')
  const results = useLoad((signal) => get<{ items: { id: string; username: string }[] }>(`/users?limit=20&q=${encodeURIComponent(q)}`, signal), [q])
  const memberIDs = groups.flatMap((g) => g.members)
  useEffect(() => {
    let live = true
    for (const id of memberIDs) {
      if (names[id]) continue
      get<{ username?: string }>(`/users/${id}`).then((u) => { if (live && u?.username) setNames((m) => ({ ...m, [id]: u.username! })) }).catch(() => {})
    }
    return () => { live = false }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [memberIDs.join(',')])
  const emit = (gs: { name: string; members: string[] }[], al: { a: string; b: string }[]) => {
    if (gs.length === 0) { onChange(undefined); return }
    onChange({ groups: gs, allow: al.filter((p) => gs.some((g) => g.name === p.a) && gs.some((g) => g.name === p.b)) })
  }
  const setGroups = (gs: { name: string; members: string[] }[]) => emit(gs, allow)
  const addGroup = () => {
    const name = newGroup.trim()
    if (!name || groups.some((g) => g.name === name)) return
    setNewGroup('')
    setGroups([...groups, { name, members: [] }])
  }
  const renameGroup = (old: string, next: string) => {
    const name = next.trim()
    if (!name || name === old || groups.some((g) => g.name === name)) return
    emit(groups.map((g) => (g.name === old ? { ...g, name } : g)), allow.map((p) => ({ a: p.a === old ? name : p.a, b: p.b === old ? name : p.b })))
  }
  const removeGroup = (name: string) => setGroups(groups.filter((g) => g.name !== name))
  const addMember = (id: string, username: string) => {
    const to = target || groups[0]?.name
    if (!to) return
    setNames((m) => ({ ...m, [id]: username }))
    setGroups(groups.map((g) => {
      const members = g.members.filter((m) => m !== id)
      return g.name === to ? { ...g, members: [...members, id] } : { ...g, members }
    }))
  }
  const removeMember = (group: string, id: string) => setGroups(groups.map((g) => (g.name === group ? { ...g, members: g.members.filter((m) => m !== id) } : g)))
  const togglePair = (a: string, b: string, on: boolean) => {
    const rest = allow.filter((p) => !((p.a === a && p.b === b) || (p.a === b && p.b === a)))
    emit(groups, on ? [...rest, { a, b }] : rest)
  }
  const pairOn = (a: string, b: string) => allow.some((p) => (p.a === a && p.b === b) || (p.a === b && p.b === a))
  const groupOf = (id: string) => groups.find((g) => g.members.includes(id))?.name
  return (
    <div style={{ display: 'grid', gap: 8 }}>
      {groups.map((g) => (
        <div key={g.name} style={{ display: 'grid', gap: 4 }}>
          <div className="row" style={{ flexWrap: 'nowrap' }}>
            <GlassFieldInput defaultValue={g.name} onBlur={(e) => renameGroup(g.name, e.target.value)} placeholder={t('分组名')} style={{ width: 160 }} />
            <span className="sub">{t('{n} 名成员', { n: g.members.length })}</span>
            <GlassButton size="sm" danger onClick={() => removeGroup(g.name)}>{t('删除分组')}</GlassButton>
          </div>
          <div className="row" style={{ flexWrap: 'wrap', gap: 6 }}>
            {g.members.length === 0 && <span className="sub">{t('暂无成员，用下方搜索添加')}</span>}
            {g.members.map((id) => (
              <span key={id} className="row" style={{ gap: 4, border: '1px solid var(--line)', borderRadius: 999, padding: '2px 4px 2px 10px' }}>
                <span className="small">{names[id] ?? id}</span>
                <GlassButton size="sm" onClick={() => removeMember(g.name, id)}>×</GlassButton>
              </span>
            ))}
          </div>
        </div>
      ))}
      <div className="row">
        <GlassFieldInput value={newGroup} onChange={(e) => setNewGroup(e.target.value)} placeholder={t('新分组名，如 家庭')} onKeyDown={(e) => { if (e.key === 'Enter') { e.preventDefault(); addGroup() } }} />
        <GlassButton size="sm" material="tinted" disabled={!newGroup.trim()} onClick={addGroup}>{t('新增分组')}</GlassButton>
      </div>
      {groups.length > 0 && (
        <>
          <div className="row">
            <GlassFieldInput value={q} onChange={(e) => setQ(e.target.value)} placeholder={t('搜索用户（用户名 / 邮箱）')} />
            <GlassSelectField value={target || groups[0].name} onChange={(e) => setTarget(e.target.value)}>
              {groups.map((g) => <option key={g.name} value={g.name}>{t('加入「{g}」', { g: g.name })}</option>)}
            </GlassSelectField>
          </div>
          {q.trim() && (
            <div style={{ display: 'grid', gap: 4 }}>
              {(results.data?.items ?? []).map((u) => (
                <div key={u.id} className="row" style={{ flexWrap: 'nowrap' }}>
                  <span className="small" style={{ flex: 1, minWidth: 0 }}>{u.username}{groupOf(u.id) ? <span className="mute"> · {t('已在「{g}」', { g: groupOf(u.id)! })}</span> : null}</span>
                  <GlassButton size="sm" onClick={() => addMember(u.id, u.username)}>{t('加入')}</GlassButton>
                </div>
              ))}
              {results.data && results.data.items.length === 0 && <span className="sub">{t('没有匹配的用户')}</span>}
            </div>
          )}
          {groups.length > 1 && (
            <div style={{ display: 'grid', gap: 4 }}>
              <span className="sub">{t('组间放行（勾选的组对可双向互通；组内天然互通，未分组用户仅自己设备互通）')}</span>
              {groups.map((a, i) => groups.slice(i + 1).map((b) => (
                <label key={a.name + '|' + b.name} className="chk">
                  <input type="checkbox" checked={pairOn(a.name, b.name)} onChange={(e) => togglePair(a.name, b.name, e.target.checked)} />
                  {a.name} ↔ {b.name}
                </label>
              )))}
            </div>
          )}
        </>
      )}
    </div>
  )
}

export interface InboundDraft {
  core: CoreType
  protocol: ProtocolSpec
  transport: TransportSpec
  security: SecuritySpec
  sniffing: SniffSpec
}

const PROTOCOLS: Protocol[] = ['vless', 'vmess', 'trojan', 'shadowsocks', 'hysteria2', 'tuic', 'anytls', 'snell', 'shadowtls', 'naive', 'socks', 'http', 'ikev2', 'l2tp', 'ipsec', 'openvpn', 'wireguard']
const TRANSPORTS: Transport[] = ['tcp', 'udp', 'ws', 'grpc', 'httpupgrade', 'xhttp', 'kcp', 'quic']
const SECURITIES: Security[] = ['reality', 'tls', 'none']
const SS_METHODS = ['2022-blake3-aes-128-gcm', '2022-blake3-aes-256-gcm', '2022-blake3-chacha20-poly1305']

function supports(caps: CapSet[], p?: Protocol, t?: Transport, s?: Security) {
  return caps.some((c) => c.combos?.some((x) => (!p || x.protocol === p) && (!t || x.transport === t) && (!s || x.security === s)))
}

function onlyOn(all: CapSet[], p: Protocol): string {
  const who = all.filter((c) => c.combos?.some((x) => x.protocol === p)).map((c) => coreLabel[c.core])
  return who.length ? t('仅 {cores}', { cores: who.join(' / ') }) : t('无内核支持')
}

// normalize picks valid transport/security after a change.
export function normalizeDraft(d: InboundDraft, caps: CapSet[]): InboundDraft {
  const p = d.protocol.type
  let t = d.transport.type
  let s = d.security.type
  if (!supports(caps, p, t)) t = TRANSPORTS.find((x) => supports(caps, p, x)) ?? t
  if (!supports(caps, p, t, s)) s = SECURITIES.find((x) => supports(caps, p, t, x)) ?? s
  const protocol = { ...d.protocol }
  if (p !== 'vless' || t !== 'tcp' || s === 'none') { delete protocol.flow; delete protocol.testSeed }
  if (p !== 'vless' || t !== 'tcp' || (s !== 'tls' && s !== 'reality') || protocol.flow !== 'xtls-rprx-vision') delete protocol.visionUDP443
  if (p !== 'vless') { delete protocol.decryption; delete protocol.encryption }
  if (p !== 'snell') { delete protocol.snellAuth; delete protocol.snellUserId }
  if (p === 'snell' && !protocol.snellVersion) protocol.snellVersion = 5
  if (p === 'shadowsocks' && !protocol.method) protocol.method = SS_METHODS[0]
  return { ...d, protocol, transport: { ...d.transport, type: t }, security: { ...d.security, type: s } }
}

export default function InboundFields({ draft, onChange, caps, allCaps, coreChoices, certs, showFlowHint = true, nodeId, hideSnellOwner = false, showPresets = false }: {
  draft: InboundDraft
  onChange: (d: InboundDraft) => void
  caps: CapSet[] // capabilities of the selected core (or all cores for "auto")
  allCaps: CapSet[] // every core on the node, for "only on X" hints
  coreChoices?: { core: CoreType; version?: string; hint?: string }[]
  certs?: Certificate[]
  showFlowHint?: boolean
  nodeId?: string // for the REALITY scanner (probes from the node)
  hideSnellOwner?: boolean // member editor: the owner picker reads /users, which members cannot see (and the server strips snellUserId for them anyway)
  showPresets?: boolean // admin inbound editor: the S+ one-click preset row
}) {
  const [scanning, setScanning] = useState(false)
  const isXray = caps.some((c) => c.core === 'xray') // newer options are Xray-only
  const set = (patch: Partial<InboundDraft>) => onChange(normalizeDraft({ ...draft, ...patch }, caps))
  const p = draft.protocol
  const tp = draft.transport
  const s = draft.security
  const setP = (x: Partial<ProtocolSpec>) => onChange({ ...draft, protocol: { ...p, ...x } })
  const setT = (x: Partial<TransportSpec>) => onChange({ ...draft, transport: { ...tp, ...x } })
  const setS = (x: Partial<SecuritySpec>) => onChange({ ...draft, security: { ...s, ...x } })
  // REALITY: the SNI must be a name on the target's certificate.
  const destHost = hostOf(s.realityDest)
  const first = s.realityServerNames?.[0] ?? ''
  const snMismatch = s.type === 'reality' && !!first && isDomain(destHost) && baseDomain(first) !== baseDomain(destHost)
  const setDest = (dest: string) => {
    const prev = hostOf(s.realityDest), next = hostOf(dest)
    const names = s.realityServerNames ?? []
    // Names that came from the previous target follow the new one.
    const derived = names.length === 0 || (!!prev && names.every((n) => baseDomain(n) === baseDomain(prev)))
    setS(derived && isDomain(next) && baseDomain(next) !== baseDomain(prev) ? { realityDest: dest, realityServerNames: [next] } : { realityDest: dest })
  }
  const flowable = p.type === 'vless' && tp.type === 'tcp' && s.type !== 'none'

  return (
    <>
      {coreChoices && (
        <Field label={t('内核')}>
          <div className="seg seg-core">
            {coreChoices.map((c) => (
              <button key={c.core} type="button" className={'opt' + (draft.core === c.core ? ' on' : '')} aria-pressed={draft.core === c.core}
                onClick={() => onChange({ ...draft, core: c.core })}>
                {coreLabel[c.core]}<small>{c.hint ?? (c.version ? 'v' + c.version : '')}</small>
              </button>
            ))}
          </div>
        </Field>
      )}
      {showPresets && <InboundPresetBar draft={draft} caps={caps} apply={set} />}
      <Field label={t('协议')} hint={t('不受当前内核支持的协议置灰；切换内核即可使用。')}>
        <div className="seg c3">
          {PROTOCOLS.map((x) => {
            const ok = supports(caps, x)
            return (
              <button key={x} type="button" disabled={!ok} className={'opt' + (p.type === x ? ' on' : '')} aria-pressed={p.type === x}
                onClick={() => set({ protocol: { type: x, flow: x === 'vless' ? 'xtls-rprx-vision' : undefined } })}>
                {protoLabel[x]}{!ok && <small>{x === 'snell' ? t('需要 sing-box 1.14+ 统计版') : onlyOn(allCaps, x)}</small>}
              </button>
            )
          })}
        </div>
      </Field>
      <div className="form-grid inbound-connection">
        <Field label={t('传输')}>
          <div className="seg">
            {TRANSPORTS.filter((x) => supports(allCaps, p.type, x) || x === tp.type).map((x) => (
              <button key={x} type="button" disabled={!supports(caps, p.type, x)} className={'opt' + (tp.type === x ? ' on' : '')}
                onClick={() => set({ transport: { ...tp, type: x } })}>{transLabel[x]}</button>
            ))}
          </div>
        </Field>
        <Field label={t('安全')}>
          <div className="seg" style={{ gridTemplateColumns: 'minmax(0,1fr)' }}>
            {SECURITIES.filter((x) => supports(allCaps, p.type, tp.type, x) || x === s.type).map((x) => (
              <button key={x} type="button" disabled={!supports(caps, p.type, tp.type, x)} className={'opt' + (s.type === x ? ' on' : '')}
                onClick={() => set({ security: { ...s, type: x } })}>{secLabel[x]}</button>
            ))}
          </div>
        </Field>
      </div>

      {/* protocol specific */}
      {flowable && (
        <Field label={t('流控')} htmlFor="f-flow" hint={showFlowHint ? t('Vision 仅用于 TCP + TLS/REALITY') : undefined}>
          <GlassSelectField mono id="f-flow" value={p.flow ?? ''} onChange={(e) => set({ protocol: { ...p, flow: e.target.value || undefined } })}>
            <option value="xtls-rprx-vision">xtls-rprx-vision</option>
            <option value="">{t('无')}</option>
          </GlassSelectField>
        </Field>
      )}
      {flowable && p.flow === 'xtls-rprx-vision' && (
        <Field label={t('Xray 订阅客户端')} hint={t('开启后，VLESS 分享链接使用 xtls-rprx-vision-udp443，允许代理 UDP 443（QUIC / HTTP/3）。服务端仍使用普通 Vision；sing-box、mihomo 等原生订阅保持各自的 UDP 策略。')}>
          <div className="toggle">
            <span>{t('允许 UDP 443')}</span>
            <Switch label={t('允许 UDP 443')} on={!!p.visionUDP443} onChange={(v) => setP({ visionUDP443: v })} />
          </div>
        </Field>
      )}
      {flowable && p.flow && hasFeature(caps, 'vless-encryption') && <TestSeed p={p} setP={setP} />}
      {p.type === 'vless' && (hasFeature(allCaps, 'vless-encryption') || !!p.encryption) && (
        <VlessEncryption p={p} setP={setP} available={hasFeature(caps, 'vless-encryption')} />
      )}
      {p.type === 'shadowsocks' && (
        <Field label={t('加密方式')} htmlFor="f-ss" hint={t('多用户需 2022 系列；每个用户自动生成对应长度的 PSK')}>
          <GlassSelectField mono id="f-ss" value={p.method} onChange={(e) => setP({ method: e.target.value })}>
            {SS_METHODS.map((m) => <option key={m}>{m}</option>)}
          </GlassSelectField>
        </Field>
      )}
      {p.type === 'snell' && (
        <>
          <div className="notice">{t('Snell 需要 sing-box 1.14+ 和支持按用户计费的内核。每个用户使用独立密钥；停用、到期或超额后撤销授权。用户变更会重载内核并断开现有连接。')}</div>
          <Field label={t('Snell 授权模式')} htmlFor="f-snell-auth" hint={t('独立 PSK 模式每个入站只服务一名指定用户，占用独立端口；其他用户即使在同一分组也不会获得此节点。')}>
            <GlassSelectField id="f-snell-auth" value={p.snellAuth ?? 'userkey'} onChange={(e) => setP({ snellAuth: e.target.value as 'userkey' | 'psk', snellUserId: undefined, snellMode: p.snellMode === 'unsafe-raw' ? undefined : p.snellMode })}>
              <option value="userkey">{t('多用户 userkey（sing-box）')}</option><option value="psk">{t('独立 PSK / 端口（Surge 兼容）')}</option>
            </GlassSelectField>
          </Field>
          {p.snellAuth === 'psk' && !hideSnellOwner && <SnellOwner value={p.snellUserId ?? ''} onChange={(v) => setP({ snellUserId: v })} />}
          <Field label={t('Snell 服务端版本')} htmlFor="f-snell-version" hint={t('v5 输出 v4 客户端协议。Surge 使用独立 PSK 模式；v6 需 Surge iOS 5.20+ 或 Mac 6.7+，并仍需实际客户端验收。')}>
            <GlassSelectField id="f-snell-version" value={p.snellVersion ?? 5} onChange={(e) => setP({ snellVersion: Number(e.target.value) as 5 | 6, snellMode: undefined, snellObfs: undefined })}>
              <option value="5">Snell v5 (v4)</option><option value="6">Snell v6</option>
            </GlassSelectField>
          </Field>
          {p.snellVersion === 6 ? <Field label={t('流量整形')} htmlFor="f-snell-mode"><GlassSelectField id="f-snell-mode" value={p.snellMode ?? 'default'} onChange={(e) => setP({ snellMode: e.target.value })}><option>default</option><option>unshaped</option>{p.snellAuth !== 'psk' && <option>unsafe-raw</option>}</GlassSelectField></Field>
            : <Field label={t('Snell 混淆')} htmlFor="f-snell-obfs"><GlassSelectField id="f-snell-obfs" value={p.snellObfs ?? 'none'} onChange={(e) => setP({ snellObfs: e.target.value })}><option>none</option><option>http</option></GlassSelectField></Field>}
        </>
      )}
      {p.type === 'hysteria2' && (
        <div className="form-grid">
          <Field label={t('上行带宽 (Mbps)')} htmlFor="f-up"><GlassFieldInput inputClassName="mono" id="f-up" type="number" value={p.upMbps ?? ''} onChange={(e) => setP({ upMbps: Number(e.target.value) || undefined })} /></Field>
          <Field label={t('下行带宽 (Mbps)')} htmlFor="f-down"><GlassFieldInput inputClassName="mono" id="f-down" type="number" value={p.downMbps ?? ''} onChange={(e) => setP({ downMbps: Number(e.target.value) || undefined })} /></Field>
          <label className="chk full"><input type="checkbox" checked={p.obfs === 'salamander'} onChange={(e) => setP({ obfs: e.target.checked ? 'salamander' : undefined })} />{t('Salamander 混淆（密码自动生成）')}</label>
        </div>
      )}
      {p.type === 'tuic' && (
        <Field label={t('拥塞控制')} htmlFor="f-cc">
          <GlassSelectField mono id="f-cc" value={p.congestionControl ?? 'bbr'} onChange={(e) => setP({ congestionControl: e.target.value })}>
            <option>bbr</option><option>cubic</option><option>new_reno</option>
          </GlassSelectField>
        </Field>
      )}
      {p.type === 'shadowtls' && (
        <div className="form-grid">
          <Field label={t('握手服务器')} htmlFor="f-hs"><GlassFieldInput inputClassName="mono" id="f-hs" value={p.handshakeServer ?? ''} onChange={(e) => setP({ handshakeServer: e.target.value })} placeholder="www.example.com:443" /></Field>
          <Field label={t('内层入站标签')} htmlFor="f-det" hint={t('常与 SS 2022 串联')}><GlassFieldInput inputClassName="mono" id="f-det" value={p.detour ?? ''} onChange={(e) => setP({ detour: e.target.value })} /></Field>
        </div>
      )}
      {p.type === 'socks' && <label className="chk"><input type="checkbox" checked={!!p.udp} onChange={(e) => setP({ udp: e.target.checked })} />{t('允许 UDP')}</label>}
      {p.type === 'ikev2' && (
        <div className="form-grid">
          <Field label={t('IPv4 地址池')} htmlFor="f-vpn-pool4" hint={t('分配给客户端的虚拟地址段，如 10.9.0.0/24')}>
            <GlassFieldInput inputClassName="mono" id="f-vpn-pool4" value={p.vpnPoolV4 ?? ''} onChange={(e) => setP({ vpnPoolV4: e.target.value })} placeholder="10.9.0.0/24" />
          </Field>
          <Field label={t('IPv6 地址池')} htmlFor="f-vpn-pool6" hint={t('可留空')}>
            <GlassFieldInput inputClassName="mono" id="f-vpn-pool6" value={p.vpnPoolV6 ?? ''} onChange={(e) => setP({ vpnPoolV6: e.target.value })} />
          </Field>
          <Field label={t('下发 DNS')} htmlFor="f-vpn-dns" hint={t('逗号分隔，客户端连上后使用')}>
            <GlassFieldInput inputClassName="mono" id="f-vpn-dns" value={(p.vpnDns ?? []).join(',')} onChange={(e) => setP({ vpnDns: e.target.value.split(',').map((x) => x.trim()).filter(Boolean) })} placeholder="1.1.1.1,8.8.8.8" />
          </Field>
          <label className="chk full"><input type="checkbox" checked={!!p.vpnSelfSigned} onChange={(e) => setP({ vpnSelfSigned: e.target.checked })} />{t('面板自签证书（专线入口只有 IP 时用；客户端需用描述文件钉扎信任）')}</label>
        </div>
      )}
      {p.type === 'l2tp' && (
        <div className="form-grid">
          <Field label={t('IPsec 预共享密钥 (PSK)')} htmlFor="f-l2tp-psk" hint={t('节点级共享，客户端配置 L2TP 时填同一个；保存后不再显示')}>
            <GlassFieldInput id="f-l2tp-psk" type="password" autoComplete="new-password" value={p.vpnPsk ?? ''} onChange={(e) => setP({ vpnPsk: e.target.value })} placeholder={t('设置 PSK')} />
          </Field>
          <Field label={t('IPv4 地址池')} htmlFor="f-l2tp-pool4" hint={t('PPP 分配给客户端的地址段，如 10.10.0.0/24；第一个可用地址作网关')}>
            <GlassFieldInput inputClassName="mono" id="f-l2tp-pool4" value={p.vpnPoolV4 ?? ''} onChange={(e) => setP({ vpnPoolV4: e.target.value })} placeholder="10.10.0.0/24" />
          </Field>
          <Field label={t('下发 DNS')} htmlFor="f-l2tp-dns" hint={t('逗号分隔，客户端连上后使用')}>
            <GlassFieldInput inputClassName="mono" id="f-l2tp-dns" value={(p.vpnDns ?? []).join(',')} onChange={(e) => setP({ vpnDns: e.target.value.split(',').map((x) => x.trim()).filter(Boolean) })} placeholder="1.1.1.1,8.8.8.8" />
          </Field>
        </div>
      )}
      {p.type === 'ipsec' && (
        <div className="form-grid">
          <Field label={t('组预共享密钥 (PSK)')} htmlFor="f-xauth-psk" hint={t('第一段认证，客户端填在组密钥/Secret 处；保存后不再显示')}>
            <GlassFieldInput id="f-xauth-psk" type="password" autoComplete="new-password" value={p.vpnPsk ?? ''} onChange={(e) => setP({ vpnPsk: e.target.value })} placeholder={t('设置 PSK')} />
          </Field>
          <Field label={t('组名')} htmlFor="f-xauth-group" hint={t('填了走 aggressive 模式（iOS 的 IPSec 类型需要）；留空走主模式')}>
            <GlassFieldInput inputClassName="mono" id="f-xauth-group" value={p.vpnGroup ?? ''} onChange={(e) => setP({ vpnGroup: e.target.value })} placeholder="vpn" />
          </Field>
          <Field label={t('IPv4 地址池')} htmlFor="f-xauth-pool4" hint={t('分配给客户端的虚拟地址段，如 10.11.0.0/24')}>
            <GlassFieldInput inputClassName="mono" id="f-xauth-pool4" value={p.vpnPoolV4 ?? ''} onChange={(e) => setP({ vpnPoolV4: e.target.value })} placeholder="10.11.0.0/24" />
          </Field>
          <Field label={t('下发 DNS')} htmlFor="f-xauth-dns" hint={t('逗号分隔，客户端连上后使用')}>
            <GlassFieldInput inputClassName="mono" id="f-xauth-dns" value={(p.vpnDns ?? []).join(',')} onChange={(e) => setP({ vpnDns: e.target.value.split(',').map((x) => x.trim()).filter(Boolean) })} placeholder="1.1.1.1,8.8.8.8" />
          </Field>
        </div>
      )}

      {p.type === 'openvpn' && (
        <div className="form-grid">
          <Field label={t('认证模式')} htmlFor="f-ovpn-mode" hint={t('证书 + 密码模式下，密码为用户的 VPN 密码，且必须与证书同名')}>
            <GlassSelectField id="f-ovpn-mode" value={p.ovpnMode ?? 'cert'} onChange={(e) => setP({ ovpnMode: e.target.value })}>
              <option value="cert">{t('纯证书')}</option>
              <option value="certpass">{t('证书 + 密码')}</option>
            </GlassSelectField>
          </Field>
          <Field label={t('IPv4 地址池')} htmlFor="f-ovpn-pool4" hint={t('分配给客户端的虚拟地址段，如 10.11.0.0/24')}>
            <GlassFieldInput inputClassName="mono" id="f-ovpn-pool4" value={p.vpnPoolV4 ?? ''} onChange={(e) => setP({ vpnPoolV4: e.target.value })} placeholder="10.11.0.0/24" />
          </Field>
          <Field label={t('下发 DNS')} htmlFor="f-ovpn-dns" hint={t('逗号分隔，客户端连上后使用')}>
            <GlassFieldInput inputClassName="mono" id="f-ovpn-dns" value={(p.vpnDns ?? []).join(',')} onChange={(e) => setP({ vpnDns: e.target.value.split(',').map((x) => x.trim()).filter(Boolean) })} placeholder="1.1.1.1,8.8.8.8" />
          </Field>
          <Field label={t('推送路由')} htmlFor="f-ovpn-routes" hint={t('逗号分隔的 CIDR，经隧道可达的内网段')}>
            <GlassFieldInput inputClassName="mono" id="f-ovpn-routes" value={(p.ovpnRoutes ?? []).join(',')} onChange={(e) => setP({ ovpnRoutes: e.target.value.split(',').map((x) => x.trim()).filter(Boolean) })} placeholder="192.168.0.0/24" />
          </Field>
          <Field label={t('最大并发连接')} htmlFor="f-ovpn-max" hint={t('0 表示不限')}>
            <GlassFieldInput inputClassName="mono" id="f-ovpn-max" type="number" min={0} value={p.ovpnMaxClients ?? 0} onChange={(e) => setP({ ovpnMaxClients: Number(e.target.value) || 0 })} />
          </Field>
          <Field label={t('监听地址（local）')} htmlFor="f-ovpn-local" hint={t('留空保持现状（监听地址为 IP 时绑定该地址，否则绑定全部接口）；填写 IP 或主机名则写入 server.conf 的 local 指令，只在该地址上监听')}>
            <GlassFieldInput inputClassName="mono" id="f-ovpn-local" value={p.ovpnLocal ?? ''} onChange={(e) => setP({ ovpnLocal: e.target.value })} placeholder="192.0.2.10" />
          </Field>
          <Field label={t('下发域后缀（DOMAIN）')} htmlFor="f-ovpn-domain" hint={t('连上后下发给客户端的 DNS 后缀（dhcp-option DOMAIN），与下发 DNS 并列；留空不下发')}>
            <GlassFieldInput inputClassName="mono" id="f-ovpn-domain" value={p.ovpnDomain ?? ''} onChange={(e) => setP({ ovpnDomain: e.target.value })} placeholder="corp.example.com" />
          </Field>
          <Field label={t('密钥重协商间隔 reneg-sec（秒）')} htmlFor="f-ovpn-reneg" hint={t('服务端与下发的客户端配置同时写入，两端一致才有意义；0 表示不写、用 OpenVPN 默认 3600')}>
            <GlassFieldInput inputClassName="mono" id="f-ovpn-reneg" type="number" min={0} value={p.ovpnRenegSec ?? 0} onChange={(e) => setP({ ovpnRenegSec: Number(e.target.value) || 0 })} />
          </Field>
          <Field label={t('隧道 MTU（tun-mtu）')} htmlFor="f-ovpn-tunmtu" hint={t('服务端与下发的客户端配置同时写入；0 表示不写、用 OpenVPN 默认 1500；范围 576–9000')}>
            <GlassFieldInput inputClassName="mono" id="f-ovpn-tunmtu" type="number" min={0} value={p.ovpnTunMtu ?? 0} onChange={(e) => setP({ ovpnTunMtu: Number(e.target.value) || 0 })} />
          </Field>
          <Field label={t('UDP mssfix')} htmlFor="f-ovpn-mssfix" hint={t('仅 UDP 入站：覆盖内置默认值 1400；0 表示用默认值；范围 100–9000')}>
            <GlassFieldInput inputClassName="mono" id="f-ovpn-mssfix" type="number" min={0} value={p.ovpnMssFix ?? 0} onChange={(e) => setP({ ovpnMssFix: Number(e.target.value) || 0 })} />
          </Field>
          <label className="chk full"><input type="checkbox" checked={!!p.ovpnDco} onChange={(e) => setP({ ovpnDco: e.target.checked })} />{t('DCO 内核加速（数据通道走内核模块：主线 ovpn 配 OpenVPN 2.7+，或 ovpn_dco_v2 配 2.6；仅下发到已加载对应模块的节点，未上报该能力的节点会显示未下发原因；且附加指令不得协商非 AEAD 加密）')}</label>
          <label className="chk full"><input type="checkbox" checked={!!p.ovpnRedirectGw} onChange={(e) => setP({ ovpnRedirectGw: e.target.checked })} />{t('全局转发（redirect-gateway，客户端全部流量走隧道）')}</label>
          <label className="chk full"><input type="checkbox" checked={!!p.ovpnStaticIp} onChange={(e) => setP({ ovpnStaticIp: e.target.checked })} />{t('静态 IP（每位用户固定隧道地址，面板按地址池顺序分配）')}</label>
          <label className="chk full"><input type="checkbox" checked={!!p.ovpnClientToClient} onChange={(e) => setP({ ovpnClientToClient: e.target.checked })} />{t('客户端互访（client-to-client，客户端之间及彼此宣告的子网可互通）')}</label>
          <Field label={t('客户端互访分级')} htmlFor="f-ovpn-inter" hint={t('非空时覆盖上面的互访开关：同组 = 仅同用户分组互访（靠 iptables 按静态 IP 隔离，无静态 IP 的客户端在分级生效时不可互访）；有组间方向规则时组间一律按规则走')}>
            <GlassSelectField id="f-ovpn-inter" value={p.ovpnInterClient ?? ''} onChange={(e) => setP({ ovpnInterClient: e.target.value })}>
              <option value="">{t('跟随互访开关')}</option>
              <option value="off">{t('禁止互访')}</option>
              <option value="group">{t('仅同组互访')}</option>
              <option value="all">{t('全部互访')}</option>
            </GlassSelectField>
          </Field>
          <Field label={t('DMZ 主机')} htmlFor="f-ovpn-dmz" hint={t('填 VPN 用户名：发往地址池内未被任何静态 IP 客户端占用的地址的外部流量会被转发给该客户端（暴露主机）。必须开启静态 IP 且该用户已分配固定地址，否则保存会被拒绝')}>
            <GlassFieldInput inputClassName="mono" id="f-ovpn-dmz" value={p.ovpnDmzUser ?? ''} onChange={(e) => setP({ ovpnDmzUser: e.target.value })} placeholder="alice-vpn" />
          </Field>
          <Field full label={t('组间方向规则')} htmlFor="f-ovpn-group-rules" hint={t('每行一条「来源分组 -> 目标分组」（分组名）：来源组客户端可访问目标组客户端及其宣告子网，反向不可。只要有一条规则，组间互通默认拒绝、只放行列明方向；组内互通仍由上面的分级决定。分组不存在会在保存时报错')}>
            <OVPNGroupRulesInput rules={p.ovpnGroupRules ?? []} onRules={(rs) => setP({ ovpnGroupRules: rs })} />
          </Field>
          <label className="chk full"><input type="checkbox" checked={!!p.ovpnBlockHostAccess} onChange={(e) => setP({ ovpnBlockHostAccess: e.target.checked })} />{t('禁止访问网关本机服务（客户端不能访问网关主机自身任何地址上的服务；不影响客户端互访与上网）')}</label>
          <label className="chk full"><input type="checkbox" checked={!!p.ovpnMultiRemote} onChange={(e) => setP({ ovpnMultiRemote: e.target.checked })} />{t('多入口故障转移（multi-remote，主入口连不上时按顺序尝试备用入口）')}</label>
          {!!p.ovpnMultiRemote && (
            <>
              <Field label={t('备用入口')} htmlFor="f-ovpn-backups" hint={t('逗号分隔的 host:port，按填写顺序写在主入口之后；备用入口必须与本入站同协议（TCP/UDP 由入站决定，配置只有一行 proto），且那一端必须能验证本面板 CA、用户在该端持有可用证书，否则连过去也会被拒绝')}>
                <GlassFieldInput inputClassName="mono" id="f-ovpn-backups" value={(p.ovpnBackupRemotes ?? []).join(',')} onChange={(e) => setP({ ovpnBackupRemotes: e.target.value.split(',').map((x) => x.trim()).filter(Boolean) })} placeholder="backup.example.com:1194" />
              </Field>
              <label className="chk full"><input type="checkbox" checked={!!p.ovpnRemoteRandom} onChange={(e) => setP({ ovpnRemoteRandom: e.target.checked })} />{t('随机顺序（remote-random，每次连接打乱入口顺序，不再按主→备顺序尝试）')}</label>
            </>
          )}
          <Field full label={t('服务端附加指令（高级）')} htmlFor="f-ovpn-server-directives" hint={t('管理员逃生口：每行一条 OpenVPN 指令，原样追加到 server.conf 末尾。与声明式渲染冲突的指令后果自负，写错可能导致内核起不来；端口、证书、密钥、management、脚本类等指令会被保存校验拒绝。')}>
            <textarea id="f-ovpn-server-directives" className="input mono" rows={4} value={p.ovpnServerDirectives ?? ''} onChange={(e) => setP({ ovpnServerDirectives: e.target.value })} placeholder={'verb 4'} />
          </Field>
          <Field full label={t('客户端追加段（高级）')} htmlFor="f-ovpn-client-extra" hint={t('管理员逃生口：每行一条 OpenVPN 指令，原样追加到下发的 .ovpn 配置末尾（用户中心下载、一次性链接与管理员导出都会带上）。与声明式渲染冲突的指令后果自负；remote、密钥材料块、auth-user-pass、脚本类等指令会被保存校验拒绝。')}>
            <textarea id="f-ovpn-client-extra" className="input mono" rows={4} value={p.ovpnClientExtra ?? ''} onChange={(e) => setP({ ovpnClientExtra: e.target.value })} placeholder={'verb 4'} />
          </Field>
          <label className="chk full"><input type="checkbox" checked={!!p.ovpnTotpRequired} onChange={(e) => setP({ ovpnTotpRequired: e.target.checked })} />{t('要求 TOTP 二次验证（仅证书 + 密码模式：密码须为「VPN 密码 + 6 位动态码」，未在用户中心绑定 TOTP 的用户将被拒绝连接）')}</label>
          <Field label={t('密码失败锁定阈值（次）')} htmlFor="f-ovpn-lock-threshold" hint={t('窗口内密码验证失败达到该次数后锁定该用户名，锁定期间密码正确也拒绝；留空用默认 5，填 0 关闭锁定。锁定只发生在节点本地，与面板登录封禁无关，触发时会在连接事件里记一条 locked')}>
            <GlassFieldInput inputClassName="mono" id="f-ovpn-lock-threshold" type="number" min={0} value={p.ovpnLockoutThreshold ?? ''} onChange={(e) => setP({ ovpnLockoutThreshold: e.target.value === '' ? undefined : Number(e.target.value) })} placeholder="5" />
          </Field>
          <Field label={t('失败计数窗口（分钟）')} htmlFor="f-ovpn-lock-window" hint={t('只统计该窗口内的失败次数；留空用默认 10')}>
            <GlassFieldInput inputClassName="mono" id="f-ovpn-lock-window" type="number" min={0} value={p.ovpnLockoutWindowMin ?? ''} onChange={(e) => setP({ ovpnLockoutWindowMin: e.target.value === '' ? undefined : Number(e.target.value) })} placeholder="10" />
          </Field>
          <Field label={t('锁定时长（分钟）')} htmlFor="f-ovpn-lock-minutes" hint={t('触发锁定后拒绝该用户名的时长；留空用默认 15')}>
            <GlassFieldInput inputClassName="mono" id="f-ovpn-lock-minutes" type="number" min={0} value={p.ovpnLockoutMinutes ?? ''} onChange={(e) => setP({ ovpnLockoutMinutes: e.target.value === '' ? undefined : Number(e.target.value) })} placeholder="15" />
          </Field>
        </div>
      )}

      {p.type === 'wireguard' && (
        <div className="form-grid">
          <Field label={t('IPv4 地址池')} htmlFor="f-wg-pool4" hint={t('分配给客户端的虚拟地址段，如 10.13.0.0/24；第一个地址作服务端地址，其余按设备钉住分配')}>
            <GlassFieldInput inputClassName="mono" id="f-wg-pool4" value={p.vpnPoolV4 ?? ''} onChange={(e) => setP({ vpnPoolV4: e.target.value })} placeholder="10.13.0.0/24" />
          </Field>
          <Field label={t('下发 DNS')} htmlFor="f-wg-dns" hint={t('逗号分隔，写入客户端 .conf 的 DNS 行')}>
            <GlassFieldInput inputClassName="mono" id="f-wg-dns" value={(p.vpnDns ?? []).join(',')} onChange={(e) => setP({ vpnDns: e.target.value.split(',').map((x) => x.trim()).filter(Boolean) })} placeholder="1.1.1.1,8.8.8.8" />
          </Field>
          <Field label={t('隧道 MTU')} htmlFor="f-wg-mtu" hint={t('服务端接口与下发的客户端配置同时写入，两端一致才有意义；0 表示用默认 1280；范围 576–9000')}>
            <GlassFieldInput inputClassName="mono" id="f-wg-mtu" type="number" min={0} value={p.wgMtu ?? 0} onChange={(e) => setP({ wgMtu: Number(e.target.value) || 0 })} />
          </Field>
          <Field label={t('推送路由')} htmlFor="f-wg-routes" hint={t('逗号分隔的 CIDR：组网模式下除地址池与设备宣告子网外、额外经隧道可达的网段，写入客户端 AllowedIPs')}>
            <GlassFieldInput inputClassName="mono" id="f-wg-routes" value={(p.wgRoutes ?? []).join(',')} onChange={(e) => setP({ wgRoutes: e.target.value.split(',').map((x) => x.trim()).filter(Boolean) })} placeholder="192.168.0.0/24" />
          </Field>
          <Field label={t('服务端公钥')} htmlFor="f-wg-pubkey" hint={t('面板在创建入站时自动生成密钥对；公钥写入客户端配置，私钥密封保存、从不下发到面板之外')}>
            <GlassFieldInput inputClassName="mono" id="f-wg-pubkey" value={p.wgServerPublicKey ?? ''} readOnly placeholder={t('保存后生成')} />
          </Field>
          <label className="chk full"><input type="checkbox" checked={!!p.wgClientToClient} onChange={(e) => setP({ wgClientToClient: e.target.checked })} />{t('客户端互访（设备之间及彼此宣告的子网可互通；关闭时服务端丢弃池内互访流量）')}</label>
          <label className="chk full"><input type="checkbox" checked={!!p.wgFullTunnel} onChange={(e) => setP({ wgFullTunnel: e.target.checked })} />{t('全隧道为默认下载模式（客户端 AllowedIPs = 0.0.0.0/0，全部流量走隧道；关闭时默认组网模式，下载时仍可临时切换）')}</label>
          <Field full label={t('互访分组（分级）')} hint={t('需开启上面的客户端互访才生效。定义分组后：同组设备互通、勾选放行的组对双向互通、未分组用户仅自己的设备互通，设备宣告的子网跟随其所属分组；不定义任何分组则全部设备互通。一个用户只能在一个分组里，加入新组会自动移出原组。成员必须是已存在的用户，保存时会校验')}>
            <WGGroupRulesEditor value={p.wgGroupRules} onChange={(v) => setP({ wgGroupRules: v })} />
          </Field>
          <label className="chk full"><input type="checkbox" checked={!!p.wgAllowDirect} onChange={(e) => setP({ wgAllowDirect: e.target.checked })} />{t('允许自研客户端直连（P2P）（开启后控制面给自研客户端下发彼此的端点，设备可点对点直连；直连流量不经节点、不计入套餐流量；关闭时不下发任何端点，自研客户端与官方客户端一样只走服务端中转）')}</label>
        </div>
      )}

      {/* transport specific */}
      {(tp.type === 'ws' || tp.type === 'httpupgrade' || tp.type === 'xhttp') && (
        <div className="form-grid">
          <Field label={t('路径')} htmlFor="f-path" hint={t('留空则随机生成')}><GlassFieldInput inputClassName="mono" id="f-path" value={tp.path ?? ''} onChange={(e) => setT({ path: e.target.value })} placeholder={t('/随机')} /></Field>
          <Field label="Host" htmlFor="f-host"><GlassFieldInput inputClassName="mono" id="f-host" value={tp.host ?? ''} onChange={(e) => setT({ host: e.target.value })} /></Field>
          {tp.type === 'xhttp' && (
            <Field label={t('XHTTP 模式')} htmlFor="f-mode">
              <GlassSelectField mono id="f-mode" value={tp.mode ?? 'auto'} onChange={(e) => setT({ mode: e.target.value })}>
                <option>auto</option><option>packet-up</option><option>stream-up</option><option>stream-one</option>
              </GlassSelectField>
            </Field>
          )}
        </div>
      )}
      {(tp.type === 'tcp' || tp.type === 'ws' || tp.type === 'httpupgrade') && hasFeature(caps, 'proxy-protocol') && (
        <label className="chk"><input type="checkbox" checked={!!tp.acceptProxyProtocol} onChange={(e) => setT({ acceptProxyProtocol: e.target.checked || undefined })} />
          {t('接收 PROXY protocol（前面有 HAProxy / Nginx stream / 中转并发送 PROXY 头时开启，否则直连客户端会失败）')}</label>
      )}
      {tp.type === 'grpc' && (
        <Field label="Service Name" htmlFor="f-svc" hint={t('留空则随机生成')}><GlassFieldInput inputClassName="mono" id="f-svc" value={tp.serviceName ?? ''} onChange={(e) => setT({ serviceName: e.target.value })} /></Field>
      )}

      {/* security specific */}
      {s.type === 'tls' && (
        <div className="form-grid">
          <Field label={t('SNI / 证书域名')} htmlFor="f-sni"><GlassFieldInput inputClassName="mono" id="f-sni" value={s.serverName ?? ''} onChange={(e) => setS({ serverName: e.target.value })} placeholder={t('默认节点域名')} /></Field>
          <Field label="ALPN" htmlFor="f-alpn"><GlassFieldInput inputClassName="mono" id="f-alpn" value={(s.alpn ?? []).join(',')} onChange={(e) => setS({ alpn: fromLines(e.target.value) })} placeholder="h2,http/1.1" /></Field>
          {certs && (
            <Field label={t('证书')} htmlFor="f-cert" full hint={t('不选则为该域名自动签发自签证书（客户端将跳过校验）')}>
              <GlassSelectField id="f-cert" value={s.certificateId ?? ''} onChange={(e) => setS({ certificateId: e.target.value || undefined })}>
                <option value="">{t('自动（自签）')}</option>
                {certs.map((c) => <option key={c.id} value={c.id}>{c.domain} · {c.provider}</option>)}
              </GlassSelectField>
            </Field>
          )}
        </div>
      )}
      {s.type === 'tls' && (
        <ECHField s={s} setS={setS} available={hasFeature(caps, 'tls-ech')} />
      )}
      {s.type === 'reality' && (
        <>
          <Field label={t('REALITY 目标站点')} htmlFor="f-dest" hint={t('私钥 / 公钥 / shortId 自动生成，私钥加密存储。目标需支持 TLS 1.3 + h2，最好支持 X25519MLKEM768')}>
            <div className="row" style={{ flexWrap: 'nowrap' }}>
              <input id="f-dest" className="input mono" style={{ flex: 1 }} value={s.realityDest ?? ''} onChange={(e) => setDest(e.target.value)} placeholder="www.wikipedia.org:443" />
              <GlassButton size="md" onClick={() => setScanning(true)}>{t('扫描')}</GlassButton>
            </div>
          </Field>
          {scanning && <RealityScanner nodeId={nodeId} onClose={() => setScanning(false)}
            onPick={(target, names) => setS({ realityDest: target, realityServerNames: names.length ? names : undefined })} />}
          <Field label="SNI（Server Names）" htmlFor="f-sn" hint={t('必须是目标站点证书里的域名；回车或逗号添加。扫描结果点「使用」会自动填入证书中的全部域名，订阅给客户端用第一个')}>
            <TagInput id="f-sn" value={s.realityServerNames ?? []} onChange={(v) => setS({ realityServerNames: v.length ? v : undefined })} placeholder={destHost || 'www.wikipedia.org'} />
          </Field>
          {snMismatch && (
            <div className="note warn">{t('SNI 与目标站点 {host} 不一致：客户端用 {sni} 握手时，目标站点会拒绝或返回别的证书，节点将连不上。', { host: destHost, sni: first })}
              <GlassButton size="sm" style={{ marginLeft: 8 }} onClick={() => setS({ realityServerNames: [destHost] })}>{t('改为 {host}', { host: destHost })}</GlassButton>
              <GlassButton size="sm" style={{ marginLeft: 6 }} onClick={() => setScanning(true)}>{t('扫描证书域名')}</GlassButton>
            </div>
          )}
          {s.realityPublicKey && <div className="hint mono">{t('公钥：{key} · shortId：{ids}', { key: s.realityPublicKey, ids: (s.realityShortIds ?? []).join(', ') })}</div>}
          {isXray && hasFeature(caps, 'reality-pq-only') && (
            <div className="note warn">{t('当前 Xray 版本（26.9.8 起）的 REALITY 只接受带 X25519MLKEM768 密钥交换的客户端：sing-box、Clash / mihomo 客户端无法连接，其订阅会自动跳过此节点。需要兼容这些客户端时，请把该入站放到 sing-box 内核，或把节点 Xray 切换到 26.7.28 及更早版本。')}</div>
          )}
          {isXray &&
            <RealityAdvanced s={s} setS={setS} mldsa={hasFeature(caps, 'reality-mldsa65')} />}
        </>
      )}
      <div className="toggle"><span>{t('流量嗅探（http / tls / quic / bittorrent；用于协议 BT 拦截）')}</span><Switch label={t('嗅探')} on={draft.sniffing.enabled} onChange={(v) => onChange({ ...draft, sniffing: { ...draft.sniffing, enabled: v } })} /></div>
      {draft.sniffing.enabled && isXray && (
        <details className="more"><summary>{t('嗅探选项')}</summary><div><SniffExtras sn={draft.sniffing} set={(sn) => onChange({ ...draft, sniffing: sn })} /></div></details>
      )}
    </>
  )
}

// hostOf strips the port from a REALITY target ("host:443", "[v6]:443").
function hostOf(dest?: string): string {
  const d = (dest ?? '').trim()
  if (d.startsWith('[')) return d.slice(1, d.indexOf(']') > 0 ? d.indexOf(']') : undefined)
  const i = d.lastIndexOf(':')
  return (i > 0 && d.indexOf(':') === i ? d.slice(0, i) : d).toLowerCase()
}

const isDomain = (h: string) => /[a-z]/i.test(h) && !h.includes(':') && h.includes('.')

// baseDomain is the last two labels (three for co.uk-style suffixes).
function baseDomain(h: string): string {
  const p = h.toLowerCase().replace(/\.$/, '').split('.')
  const n = p.length >= 3 && /^(co|com|net|org|gov|edu|ac)$/.test(p[p.length - 2]) && p[p.length - 1].length === 2 ? 3 : 2
  return p.slice(-n).join('.')
}
