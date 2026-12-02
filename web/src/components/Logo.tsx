import { initials } from '../lib/format'
import { cx } from './cx'

/** Brand mark: two offset tiles (replicated nodes), drawn two-tone like Iconsax Bulk. */
export function LogoMark({ size = 24 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 32 32" fill="none" aria-hidden className="icon">
      <rect x="3" y="10" width="19" height="19" rx="6" fill="currentColor" opacity=".38" />
      <rect x="10" y="3" width="19" height="19" rx="6" fill="currentColor" />
    </svg>
  )
}

export function Logo({ size = 22 }: { size?: number }) {
  return (
    <span className="logo">
      <LogoMark size={size} />
      <span className="logo__word">Cloudify</span>
    </span>
  )
}

export function Avatar({ name, large, className }: { name: string; large?: boolean; className?: string }) {
  return (
    <span className={cx('avatar', large && 'avatar--lg', className)} aria-hidden>
      {initials(name)}
    </span>
  )
}
