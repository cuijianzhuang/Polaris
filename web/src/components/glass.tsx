// The panel's gate to the liquid-glass kit (components/liquid-glass,
// copied as-is). The glass is opt-in: it stays off unless the user turns
// it on in Settings → Appearance (stored as polaris.glass = "on"). Even
// then it never mounts on a software renderer (SwiftShader / llvmpipe —
// headless CI, GPU-less remote desktops and VMs): the engine re-snapshots
// the page backdrop on every DOM mutation and a software renderer needs
// seconds per snapshot, stalling the whole UI. No WebGL2 at all behaves
// the same. With the pref off or absent, the classic controls render.
import { type ButtonHTMLAttributes, type CSSProperties, type InputHTMLAttributes, type ReactNode, type SelectHTMLAttributes } from 'react'
import { Icon } from './Icons'
import { GlassCard as KitCard } from './liquid-glass/glass-card'
import { type GlassInputProps } from './liquid-glass/glass-input'
import { GlassLayer } from './liquid-glass/glass-layer'
import { type GlassTabOption } from './liquid-glass/glass-tabs'
import { Button as GlisseButton, Input as GlisseInput, SegmentedControl as GlisseSegments, Switch as GlisseSwitch } from 'glisse'

let cached: boolean | null = null

// glassPref reports the stored user preference; default is off.
export function glassPref(): boolean {
  try {
    return localStorage.getItem('polaris.glass') === 'on'
  } catch {
    return false
  }
}

export function setGlassPref(on: boolean) {
  try {
    localStorage.setItem('polaris.glass', on ? 'on' : 'off')
  } catch { /* storage unavailable */ }
  cached = null
}

export function glassOK(): boolean {
  if (cached !== null) return cached
  if (!glassPref()) return (cached = false)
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
  danger?: boolean
  className?: string
  style?: CSSProperties
  children?: ReactNode
}

export function GlassButton(props: GlassButtonOwnProps & ButtonHTMLAttributes<HTMLButtonElement>) {
  const { size = 'md', material = 'clear', icon, iconPosition = 'end', tint, danger, className = '', style, children, type = 'button', ...rest } = props
  if (glassOK()) {
    // SPIKE(glisse): buttons render through glisse; tinted -> filled with the
    // panel accent, danger -> destructive, kit sizes shift one step down
    // (glisse sm/md/lg = 28/32/40 vs the kit's 32/40/48).
    const gsize = size === 'sm' ? 'md' : 'lg'
    const { background: _bg, color: _fg, ...restStyle } = (style ?? {}) as CSSProperties
    return (
      <GlisseButton
        size={gsize}
        variant={material === 'tinted' && !danger ? 'filled' : 'glass'}
        destructive={danger}
        tint={material === 'tinted' && !danger ? 'var(--pri)' : danger && material !== 'tinted' ? 'var(--bad)' : undefined}
        icon={iconPosition === 'start' ? icon : undefined}
        className={className}
        style={material === 'tinted' || danger ? restStyle : style}
        type={type}
        {...rest}
      >
        {children}
        {iconPosition === 'end' ? icon : null}
      </GlisseButton>
    )
  }
  const cls = `btn${danger ? ' danger' + (material === 'tinted' ? ' solid' : '') : material === 'tinted' ? ' pri' : ''}${size === 'sm' ? ' sm' : ''} ${className}`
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
    return <GlisseSegments items={options.map((o) => ({ value: o.value, label: <>{o.icon}{o.label}</> }))} value={value} onValueChange={(v) => onValueChange(v as T)} size={size} aria-label={ariaLabel ?? ''} />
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

// GlassLayerMount renders the kit's glass layer inside a host the caller
// marks with glassHostProps (data-glass-host). For surfaces the kit has no
// component for (toasts, menu panels): the host keeps its own CSS surface
// colour and the layer adds the glass light over it. Renders nothing when
// the gate is closed, leaving the classic surface untouched.
// GlassSelectField: a native <select> in a glass shell. The kit's
// GlassSelect is a labelled form control with an options-array API; the
// panel's hundred selects carry JSX options, dynamic maps and native
// form semantics, so — like GlassSwitch — this wraps the native element
// in a GlassLayer host instead. The closed control is glass; the open
// dropdown stays OS-native, as with any native select.
export function GlassSelectField({ fieldSize = 'md', mono, className, children, ...props }: { fieldSize?: 'sm' | 'md'; mono?: boolean } & SelectHTMLAttributes<HTMLSelectElement>) {
  if (!glassOK()) return <select className={'input' + (mono ? ' mono' : '') + (className ? ' ' + className : '')} {...props}>{children}</select>
  const h = fieldSize === 'sm' ? 32 : 40
  return (
    <span data-glass-host="" className="gselect relative inline-flex w-full rounded-xl" style={{ height: h, opacity: props.disabled ? 0.55 : 1 }}>
      <GlassLayer material="tinted" />
      <select {...props} className={`relative z-10 w-full appearance-none bg-transparent outline-none ${mono ? 'mono' : ''}`} style={{ height: h, padding: '0 30px 0 12px', font: 'inherit', fontSize: 14, color: 'var(--ink)' }}>{children}</select>
      <span aria-hidden="true" style={{ position: 'absolute', right: 10, top: '50%', transform: 'translateY(-50%)', pointerEvents: 'none', color: 'var(--mute)', display: 'inline-flex' }}><span style={{ display: 'inline-flex', transform: 'rotate(90deg)' }}><Icon.Chevron /></span></span>
    </span>
  )
}

export function GlassLayerMount({ material = 'tinted', tint, blur, live }: { material?: 'clear' | 'tinted'; tint?: number; blur?: number; live?: boolean }) {
  if (!glassOK()) return null
  return <GlassLayer material={material} tint={tint} blur={blur} live={live} />
}

export function glassHostProps(): Record<string, string> {
  return glassOK() ? { 'data-glass-host': '' } : {}
}

// GlassSwitch keeps the panel switch contract (40×22, role=switch, aria
// label, on = --pri) and puts the glass on the track itself: the tinted
// layer paints the track's own colour, the classic white knob rides on
// top. The kit's Switch cannot be used: it forces a visible label (or
// drops the accessible name), which the panel's Field layout forbids.
export function GlassSwitch({ on, onChange, label, disabled }: { on: boolean; onChange: (v: boolean) => void; label: string; disabled?: boolean }) {
  if (!glassOK()) {
    return <button type="button" role="switch" aria-checked={on} aria-label={label} disabled={disabled} className={'switch' + (on ? ' on' : '')} onClick={() => onChange(!on)} />
  }
  // SPIKE(glisse): the iOS switch, larger than the panel's 40x22 contract.
  return <GlisseSwitch checked={on} onCheckedChange={onChange} aria-label={label} disabled={disabled} />
}

// GlassFieldInput is the kit text field behind the gate. Panel fields
// manage their own values, so the kit's clear droplet is off unless the
// caller asks for it. Without glass it renders the classic .input.
export function GlassFieldInput(props: Omit<GlassInputProps, 'value'> & { value?: string | number }) {
  const { size = 'md', clearable = false, className = 'w-full gfield', ...rest } = props
  // The kit types value as string; panel number fields hold numeric state.
  // A number renders identically on the native input, so coerce here.
  if (typeof rest.value === 'number') rest.value = String(rest.value)
  if (glassOK()) {
    // SPIKE(glisse): panel fields drive native onChange; glisse reports
    // onValueChange, so synthesize the value-only event handlers read.
    const { start, end, material: _m, tint: _t, blur: _b, optics: _o, shake: _sh, clearLabel: _cl, inputClassName: _ic, onChange, ...gprops } = rest as GlassInputProps & Record<string, any>
    return <GlisseInput size={size === 'sm' ? 'md' : 'lg'} clearable={clearable} className={className} icon={start as ReactNode} trailing={end as ReactNode} onValueChange={(v) => { if (onChange) (onChange as any)({ target: { value: v }, currentTarget: { value: v } }) }} {...(gprops as any)} />
  }
  const { start: _start, end: _end, material: _material, tint: _tint, blur: _blur, optics: _optics, shake: _shake, clearLabel: _clearLabel, inputClassName, ...inputProps } = rest as GlassInputProps & Record<string, unknown>
  return <input className={'input' + (inputClassName ? ' ' + inputClassName : '')} {...(inputProps as InputHTMLAttributes<HTMLInputElement>)} />
}
