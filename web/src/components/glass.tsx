// The panel's gate to the liquid glass. The glass is a CSS material
// (glass.css: translucent surface + backdrop blur/saturate + a bright
// rim and top specular line — the same recipe the portal uses), applied
// to the panel's classic controls when the user opts in. There is no
// rendering engine any more: the previous WebGL kit re-snapshotted the
// page backdrop on every DOM mutation (jank on polling pages, seconds
// per snapshot on software renderers its gate could not always detect)
// and its controller-driven input dropped keystrokes under WebKit.
// Every control below keeps its classic DOM and semantics; the gate
// only adds material classes. Opt-in via Settings → Appearance, stored
// as polaris.glass = "on"; off or absent renders the classic controls
// untouched.
import { forwardRef, type ButtonHTMLAttributes, type CSSProperties, type InputHTMLAttributes, type ReactNode, type SelectHTMLAttributes } from 'react'
import { Icon } from './Icons'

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
  ghost?: boolean
  icon?: ReactNode
  iconPosition?: 'start' | 'end'
  tint?: number
  danger?: boolean
  className?: string
  style?: CSSProperties
  children?: ReactNode
}

export function GlassButton(props: GlassButtonOwnProps & ButtonHTMLAttributes<HTMLButtonElement>) {
  const { size = 'md', material = 'clear', ghost, icon, iconPosition = 'end', tint: _tint, danger, className = '', style, children, type = 'button', ...rest } = props
  const on = glassOK() && !ghost
  const cls = `btn${ghost ? ' ghost' : danger ? ' danger' + (material === 'tinted' ? ' solid' : '') : material === 'tinted' ? ' pri' : ''}${size === 'sm' ? ' sm' : ''}${on ? ' gbtn' : ''} ${className}`
  const st = style
  return (
    <button type={type} className={cls} style={st} {...rest}>
      {iconPosition === 'start' && icon}
      {children}
      {iconPosition === 'end' && icon}
    </button>
  )
}

export function GlassCard({ className = '', style, children }: { className?: string; style?: CSSProperties; children?: ReactNode }) {
  return (
    <div className={`card${glassOK() ? ' gcard' : ''} ${className}`} style={style}>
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
  const g = glassOK() ? ' gseg' : ''
  if (size === 'lg') {
    return (
      <div className={'seg' + g} role="tablist" aria-label={ariaLabel}>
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
    <span className={'seg-mini' + g} role="tablist" aria-label={ariaLabel}>
      {options.map((o) => (
        <button key={o.value} type="button" role="tab" aria-selected={o.value === value} className={o.value === value ? 'on' : ''} onClick={() => onValueChange(o.value)}>
          {o.icon}
          {o.label}
        </button>
      ))}
    </span>
  )
}

// GlassSelectField: a native <select> in a glass shell. The panel's
// selects carry JSX options, dynamic maps and native form semantics, so
// the native element stays and only the closed control's surface is
// glass; the open dropdown stays OS-native, as with any native select.
export function GlassSelectField({ fieldSize = 'md', mono, className, children, ...props }: { fieldSize?: 'sm' | 'md'; mono?: boolean } & SelectHTMLAttributes<HTMLSelectElement>) {
  if (!glassOK()) return <select className={'input' + (mono ? ' mono' : '') + (className ? ' ' + className : '')} {...props}>{children}</select>
  const h = fieldSize === 'sm' ? 32 : 40
  return (
    <span data-glass-host="" className={'gselect relative inline-flex w-full' + (className ? ' ' + className : '')} style={{ height: h, borderRadius: 12, opacity: props.disabled ? 0.55 : 1 }}>
      <select {...props} className={`relative z-10 w-full appearance-none bg-transparent outline-none ${mono ? 'mono' : ''}`} style={{ height: h, padding: '0 30px 0 12px', font: 'inherit', fontSize: 14, color: 'var(--ink)' }}>{children}</select>
      <span aria-hidden="true" style={{ position: 'absolute', right: 10, top: '50%', transform: 'translateY(-50%)', pointerEvents: 'none', color: 'var(--mute)', display: 'inline-flex' }}><span style={{ display: 'inline-flex', transform: 'rotate(90deg)' }}><Icon.Chevron /></span></span>
    </span>
  )
}

// GlassLayerMount is kept for call-site compatibility (toasts, the
// mobile tab bar): those hosts now take the material from CSS keyed on
// glassHostProps' data attribute, so there is nothing to mount.
export function GlassLayerMount(_props: { material?: 'clear' | 'tinted'; tint?: number; blur?: number; live?: boolean }) {
  return null
}

export function glassHostProps(): Record<string, string> {
  return glassOK() ? { 'data-glass-host': '' } : {}
}

// GlassSwitch keeps the panel switch contract (role=switch, aria label);
// the gate only adds the material class to the classic switch.
export function GlassSwitch({ on, onChange, label, disabled }: { on: boolean; onChange: (v: boolean) => void; label: string; disabled?: boolean }) {
  return <button type="button" role="switch" aria-checked={on} aria-label={label} disabled={disabled} className={'switch' + (on ? ' on' : '') + (glassOK() ? ' gswitch' : '')} onClick={() => onChange(!on)} />
}

// GlassFieldInput: the panel's native <input>; the gate only adds the
// material class. Fields keep their native semantics (number, password,
// datalist, IME) in both modes.
export type GlassFieldInputProps = Omit<InputHTMLAttributes<HTMLInputElement>, 'size'> & {
  size?: 'sm' | 'md' | 'lg'
  start?: ReactNode
  end?: ReactNode
  clearable?: boolean
  inputClassName?: string
}

export const GlassFieldInput = forwardRef<HTMLInputElement, GlassFieldInputProps & { value?: string | number }>(function GlassFieldInput(props, ref) {
  const { size: _size, start: _start, end: _end, clearable: _clearable, className = 'w-full gfield', inputClassName, ...rest } = props
  if (typeof rest.value === 'number') rest.value = String(rest.value)
  // Classic mode drops the caller's layout class (the classic .input is
  // full-width already), as the pre-CSS facade did; glass mode keeps it
  // so flex rows shrink the field like the old kit host (.row > .gfield).
  const cls = glassOK() ? `input ginput ${className}` : 'input'
  return <input ref={ref} className={cls + (inputClassName ? ' ' + inputClassName : '')} {...rest} />
})
