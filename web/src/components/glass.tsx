// The panel's gate to the liquid-glass kit (components/liquid-glass,
// copied as-is). The engine re-snapshots the page backdrop on every DOM
// mutation; with a hardware WebGL2 renderer that costs a frame, but a
// software renderer (SwiftShader / llvmpipe — headless CI, GPU-less
// remote desktops and VMs) needs seconds per snapshot and the whole UI
// stalls. On software renderers the glass never mounts and the classic
// controls render instead; no WebGL2 at all behaves the same. A stored
// polaris.glass of "on" / "off" overrides the detection.
import { type ButtonHTMLAttributes, type CSSProperties, type ReactNode } from 'react'
import { GlassButton as KitButton, type GlassButtonProps } from './liquid-glass/glass-button'
import { GlassCard as KitCard } from './liquid-glass/glass-card'
import { GlassTabs as KitTabs, type GlassTabOption } from './liquid-glass/glass-tabs'

let cached: boolean | null = null

export function glassOK(): boolean {
  if (cached !== null) return cached
  try {
    const forced = localStorage.getItem('polaris.glass')
    if (forced === 'on') return (cached = true)
    if (forced === 'off') return (cached = false)
  } catch { /* storage unavailable */ }
  try {
    const gl = document.createElement('canvas').getContext('webgl2')
    if (!gl) return (cached = false)
    const ext = gl.getExtension('WEBGL_debug_renderer_info')
    const renderer = ext ? String(gl.getParameter(ext.UNMASKED_RENDERER_WEBGL) || '') : ''
    cached = !/swiftshader|llvmpipe|softpipe|software/i.test(renderer)
  } catch {
    cached = true
  }
  return cached
}

type GlassButtonOwnProps = {
  size?: 'sm' | 'md' | 'lg'
  material?: 'clear' | 'tinted'
  icon?: ReactNode
  iconPosition?: 'start' | 'end'
  tint?: number
  className?: string
  style?: CSSProperties
  children?: ReactNode
}

export function GlassButton(props: GlassButtonOwnProps & ButtonHTMLAttributes<HTMLButtonElement>) {
  const { size = 'md', material = 'clear', icon, iconPosition = 'end', tint, className = '', style, children, type = 'button', ...rest } = props
  if (glassOK()) {
    return (
      <KitButton size={size} material={material} icon={icon} iconPosition={iconPosition} tint={tint} className={className} style={style} type={type} {...(rest as GlassButtonProps)}>
        {children}
      </KitButton>
    )
  }
  const cls = `btn${material === 'tinted' ? ' pri' : ''}${size === 'sm' ? ' sm' : ''} ${className}`
  const st = size === 'lg' ? { minHeight: 46, ...style } : style
  return (
    <button type={type} className={cls} style={st} {...rest}>
      {iconPosition === 'start' && icon}
      {children}
      {iconPosition === 'end' && icon}
    </button>
  )
}

export function GlassCard({ className = '', style, children }: { className?: string; style?: CSSProperties; children?: ReactNode }) {
  if (glassOK()) return <KitCard className={className} style={style}>{children}</KitCard>
  return (
    <div className={`card ${className}`} style={style}>
      {children}
    </div>
  )
}

export function GlassTabs<T extends string>({
  options,
  value,
  onValueChange,
  size = 'md',
  'aria-label': ariaLabel,
}: {
  options: readonly GlassTabOption<T>[]
  value: T | null
  onValueChange: (value: T) => void
  size?: 'sm' | 'md' | 'lg'
  'aria-label'?: string
}) {
  if (glassOK()) {
    return <KitTabs options={options} value={value} onValueChange={onValueChange} size={size} aria-label={ariaLabel ?? ''} />
  }
  if (size === 'lg') {
    return (
      <div className="seg" role="tablist" aria-label={ariaLabel}>
        {options.map((o) => (
          <button key={o.value} type="button" role="tab" aria-selected={o.value === value} className={'opt' + (o.value === value ? ' on' : '')} onClick={() => onValueChange(o.value)}>
            {o.icon}
            {o.label}
          </button>
        ))}
      </div>
    )
  }
  return (
    <span className="seg-mini" role="tablist" aria-label={ariaLabel}>
      {options.map((o) => (
        <button key={o.value} type="button" role="tab" aria-selected={o.value === value} className={o.value === value ? 'on' : ''} onClick={() => onValueChange(o.value)}>
          {o.icon}
          {o.label}
        </button>
      ))}
    </span>
  )
}
