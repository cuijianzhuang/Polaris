// Preset picker for the inbound editor: one click fills the draft
// with a common (or top-tier S+) protocol combination for the core. Key
// material that lives in the draft (VLESS Encryption, ML-DSA-65) is
// generated through the /tools endpoints first; everything else
// (REALITY keys, ECH keys) follows the normal save-time generation.
import { post } from '../api'
import type { CapSet } from '../types'
import { presetsFor, type InboundPreset } from '../inboundPresets'
import type { InboundDraft } from './InboundFields'
import { Field, useAction } from './ui'
import { t } from '../i18n'

export default function InboundPresetBar({ draft, caps, apply }: {
  draft: InboundDraft
  caps: CapSet[]
  apply: (patch: Partial<InboundDraft>) => void
}) {
  const { busy, run } = useAction()
  const presets = presetsFor(draft.core, caps)
  if (!presets.length) return null
  const pick = (p: InboundPreset) => run(async () => {
    const protocol = { ...p.protocol }
    const security = { ...p.security }
    if (p.encAuth) {
      const r = await post<{ decryption: string; encryption: string }>('/tools/vlessenc', { auth: p.encAuth })
      protocol.decryption = r.decryption
      protocol.encryption = r.encryption
    }
    if (p.mldsa65) {
      const r = await post<{ seed: string; verify: string }>('/tools/mldsa65', {})
      security.realityMldsa65Seed = r.seed
      security.realityMldsa65Verify = r.verify
    }
    // Keep a TLS SNI / certificate the user already picked.
    if (security.type === 'tls') {
      if (draft.security.serverName && !security.serverName) security.serverName = draft.security.serverName
      if (draft.security.certificateId && !security.certificateId) security.certificateId = draft.security.certificateId
    }
    apply({ protocol, transport: { ...p.transport }, security })
  }, t('已应用模板：{name}', { name: p.name }))
  return (
    <Field label={t('常用模板')} hint={t('一键填入常用入站组合（S+ 最强组合与各协议常用模板）；密钥在保存时自动生成，填入后仍可逐项调整。')}>
      <div className="preset-grid">
        {presets.map((p) => (
          <button key={p.id} type="button" className="preset-tile" disabled={busy} onClick={() => pick(p)}>
            <span className="preset-name">{p.name}</span>
            <span className="preset-desc">{t(p.desc)}</span>
          </button>
        ))}
      </div>
    </Field>
  )
}
