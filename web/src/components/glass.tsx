// The panel's gate to the liquid glass, now powered by glisse (npm):
// CSS backdrop-filter + per-element SVG displacement lenses — no WebGL
// snapshot engine, so none of the old kit's failure modes (full-page
// re-snapshots on every DOM mutation, software-renderer stalls,
// mis-registered layers on transformed hosts).
//
// The glass is opt-in: it stays off unless the user turns it on in
// Settings → Appearance (stored as polaris.glass = "on"); with the pref
// off or absent every control below renders its classic form.
//
// Simple controls (button, tabs, switch) render glisse's own components.
// Behaviour-heavy fields (text input, select) keep the panel's native
// element inside a glisse Glass shell: the material is glisse's, the
// box, typography and semantics stay the panel's — the same split the
// old GlassSelectField used, now applied to inputs too.
import { forwardRef, type ButtonHTMLAttributes, type CSSProperties, type InputHTMLAttributes, type ReactNode, type SelectHTMLAttributes } from 'react'
import { Icon } from './Icons'
import { Button as GlisseButton, Glass as GlisseGlass, SegmentedControl as GlisseSegments, Switch as GlisseSwitch, TabBar as GlisseTabBar } from 'glisse'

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
  return (cached = glassPref())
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
  const { size = 'md', material = 'clear', icon, iconPosition = 'end', tint: _tint, danger, className = '', style, children, type = 'button', ...rest } = props
  if (glassOK()) {
    // glisse sizes run one step smaller than the old kit's (28/32/40 vs
    // 32/40/48): panel sm -> glisse md, md/lg -> glisse lg. A tinted
    // button becomes glisse's filled variant in the panel accent (the
    // caller's inline pri background is dropped, glisse paints it); a
    // danger button is glisse's destructive glass.
    // Only the background is dropped (glisse paints the fill from the
    // tint); the caller's label colour stays — with a light accent in
    // dark mode the fill is near-white and glisse's default white label
    // would vanish on it.
    const { background: _bg, ...restStyle } = (style ?? {}) as CSSProperties
    return (
      <GlisseButton
        size={size === 'sm' ? 'md' : 'lg'}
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
  if (glassOK()) return <GlisseGlass className={className} style={style}>{children}</GlisseGlass>
  return (
    <div className={`card ${className}`} style={style}>
      {children}
    </div>
  )
}

export type GlassTabOption<T extends string = string> = { value: T; label: ReactNode; icon?: ReactNode }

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

// GlassLayerMount renders a glisse glass layer inside a host the caller
// marks with glassHostProps (data-glass-host). For surfaces glisse has
// no component for (toasts, the mobile tab bar): the host keeps its own
// layout and the layer adds the glass material over it. Renders nothing
// when the gate is closed, leaving the classic surface untouched. The
// old kit's material/tint/blur/live props have no glisse equivalent and
// are accepted only so call sites stay unchanged.
export function GlassLayerMount(_props: { material?: 'clear' | 'tinted'; tint?: number; blur?: number; live?: boolean }) {
  if (!glassOK()) return null
  return <GlisseGlass aria-hidden="true" style={{ position: 'absolute', inset: 0, borderRadius: 'inherit', pointerEvents: 'none' }} />
}

export function glassHostProps(): Record<string, string> {
  return glassOK() ? { 'data-glass-host': '' } : {}
}

// GlassSelectField: a native <select> in a glisse glass shell. The
// panel's hundred selects carry JSX options, dynamic maps and native
// form semantics, so — like the input below — the native element stays
// and only the closed control's surface is glass; the open dropdown
// stays OS-native, as with any native select.
export function GlassSelectField({ fieldSize = 'md', mono, className, children, ...props }: { fieldSize?: 'sm' | 'md'; mono?: boolean } & SelectHTMLAttributes<HTMLSelectElement>) {
  if (!glassOK()) return <select className={'input' + (mono ? ' mono' : '') + (className ? ' ' + className : '')} {...props}>{children}</select>
  const h = fieldSize === 'sm' ? 32 : 40
  return (
    <span data-glass-host="" className={'gselect relative inline-flex w-full' + (className ? ' ' + className : '')} style={{ height: h, borderRadius: 12, opacity: props.disabled ? 0.55 : 1 }}>
      <GlisseGlass aria-hidden="true" style={{ position: 'absolute', inset: 0, borderRadius: 12, pointerEvents: 'none' }} />
      <select {...props} className={`relative z-10 w-full appearance-none bg-transparent outline-none ${mono ? 'mono' : ''}`} style={{ height: h, padding: '0 30px 0 12px', font: 'inherit', fontSize: 14, color: 'var(--ink)' }}>{children}</select>
      <span aria-hidden="true" style={{ position: 'absolute', right: 10, top: '50%', transform: 'translateY(-50%)', pointerEvents: 'none', color: 'var(--mute)', display: 'inline-flex' }}><span style={{ display: 'inline-flex', transform: 'rotate(90deg)' }}><Icon.Chevron /></span></span>
    </span>
  )
}

// GlassSwitch keeps the panel switch contract (role=switch, aria label)
// on glisse's iOS switch; its on-fill takes the panel accent through
// --lg-on (see glass.css).
export function GlassSwitch({ on, onChange, label, disabled }: { on: boolean; onChange: (v: boolean) => void; label: string; disabled?: boolean }) {
  if (!glassOK()) {
    return <button type="button" role="switch" aria-checked={on} aria-label={label} disabled={disabled} className={'switch' + (on ? ' on' : '')} onClick={() => onChange(!on)} />
  }
  return <GlisseSwitch checked={on} onCheckedChange={onChange} aria-label={label} disabled={disabled} />
}

// GlassFieldInput: the panel's native <input> in a glisse glass shell.
// Panel fields manage their own values and native semantics (number,
// password, datalist, IME), so the element stays native — the old kit's
// controller-driven input dropped keystrokes under WebKit — and the
// shell supplies the glass surface, sized like the select shell.
// Without glass it renders the classic .input.
export type GlassFieldInputProps = Omit<InputHTMLAttributes<HTMLInputElement>, 'size'> & {
  size?: 'sm' | 'md' | 'lg'
  start?: ReactNode
  end?: ReactNode
  clearable?: boolean
  inputClassName?: string
}

export const GlassFieldInput = forwardRef<HTMLInputElement, GlassFieldInputProps & { value?: string | number }>(function GlassFieldInput(props, ref) {
  const { size = 'md', start, end, clearable: _clearable, className = 'w-full gfield', inputClassName, ...rest } = props
  // The native input wants a string value; panel number fields hold
  // numeric state, which renders identically once coerced.
  if (typeof rest.value === 'number') rest.value = String(rest.value)
  if (!glassOK()) {
    return <input ref={ref} className={'input' + (inputClassName ? ' ' + inputClassName : '')} {...rest} />
  }
  const h = size === 'sm' ? 32 : 40
  return (
    <span data-glass-host="" className={'gfield-shell relative inline-flex ' + className} style={{ height: h, borderRadius: 12, opacity: rest.disabled ? 0.55 : 1 }}>
      <GlisseGlass aria-hidden="true" style={{ position: 'absolute', inset: 0, borderRadius: 12, pointerEvents: 'none' }} />
      {start && <span aria-hidden="true" style={{ position: 'absolute', left: 10, top: '50%', transform: 'translateY(-50%)', pointerEvents: 'none', color: 'var(--mute)', display: 'inline-flex', zIndex: 11 }}>{start}</span>}
      <input ref={ref} {...rest} className={'relative w-full bg-transparent outline-none' + (inputClassName ? ' ' + inputClassName : '')} style={{ height: h, padding: start ? '0 12px 0 34px' : end ? '0 34px 0 12px' : '0 12px', font: 'inherit', fontSize: 14, color: 'var(--ink)', zIndex: 10 }} />
      {end && <span aria-hidden="true" style={{ position: 'absolute', right: 10, top: '50%', transform: 'translateY(-50%)', pointerEvents: 'none', color: 'var(--mute)', display: 'inline-flex', zIndex: 11 }}>{end}</span>}
    </span>
  )
})

// GlassTabBar is the phone bottom bar on glisse's iOS tab bar (the
// selection springs between tabs). The caller owns routing: items are
// plain values, the current value is derived from the route, and a
// change request is handed back. Rendered only when the gate is open —
// the caller keeps the classic .mtabs markup for the closed gate.
export function GlassTabBar({ items, value, onValueChange, label }: {
  items: { value: string; label: ReactNode; icon?: ReactNode }[]
  value: string | null
  onValueChange: (value: string) => void
  label: string
}) {
  return (
    <nav className="mtabs-glass" aria-label={label}>
      <GlisseTabBar items={items} value={value} onValueChange={onValueChange} />
    </nav>
  )
}
