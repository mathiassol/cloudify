import type { ReactNode } from 'react'
import { cx } from './cx'

export type Tone = 'neutral' | 'accent' | 'success' | 'warning' | 'danger'

export function Badge({ tone = 'neutral', mono, children, className }: { tone?: Tone; mono?: boolean; children: ReactNode; className?: string }) {
  return <span className={cx('badge', tone !== 'neutral' && `badge--${tone}`, mono && 'badge--mono', className)}>{children}</span>
}

export function StatusDot({ tone = 'neutral', label }: { tone?: Tone; label?: ReactNode }) {
  const dot = <span className={cx('dot', tone !== 'neutral' && `dot--${tone}`)} aria-hidden />
  if (!label) return dot
  return (
    <span className="status">
      {dot}
      {label}
    </span>
  )
}
