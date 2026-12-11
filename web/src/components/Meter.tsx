import { useId, type ReactNode } from 'react'
import { cx } from './cx'

/** Thin usage bar. Turns warning above 80% and danger above 95% unless a tone is given. */
export function Meter({
  value,
  label,
  detail,
  tone,
  className,
  ariaLabel,
}: {
  /** 0..1 */
  value: number
  label?: ReactNode
  detail?: ReactNode
  tone?: 'accent' | 'neutral' | 'warning' | 'danger'
  className?: string
  /** Name for screen readers when there is no visible label. */
  ariaLabel?: string
}) {
  const id = useId()
  const v = Number.isFinite(value) ? Math.min(1, Math.max(0, value)) : 0
  const t = tone ?? (v > 0.95 ? 'danger' : v > 0.8 ? 'warning' : 'neutral')
  return (
    <div className={cx('meter', `meter--${t}`, className)}>
      {(label || detail) && (
        <div className="meter__head">
          <span className="meter__label" id={id}>
            {label}
          </span>
          <span className="meter__detail tnum">{detail}</span>
        </div>
      )}
      <div
        className="meter__track"
        role="meter"
        aria-labelledby={label ? id : undefined}
        aria-label={label ? undefined : (ariaLabel ?? 'Usage')}
        aria-valuetext={typeof detail === 'string' ? detail : undefined}
        aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(v * 100)}>
        <span className="meter__fill" style={{ width: `${v * 100}%` }} />
      </div>
    </div>
  )
}
