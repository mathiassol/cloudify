import type { CSSProperties } from 'react'
import { cx } from './cx'

export function Skeleton({
  width = '100%',
  height = 14,
  radius,
  className,
  style,
}: {
  width?: number | string
  height?: number | string
  radius?: number
  className?: string
  style?: CSSProperties
}) {
  return <span aria-hidden className={cx('skeleton', className)} style={{ width, height, borderRadius: radius, ...style }} />
}

/** A few lines of placeholder text. */
export function SkeletonText({ lines = 3 }: { lines?: number }) {
  return (
    <div className="stack" style={{ ['--gap' as string]: '10px' }} aria-busy aria-label="Loading">
      {Array.from({ length: lines }, (_, i) => (
        <Skeleton key={i} width={i === lines - 1 ? '60%' : '100%'} />
      ))}
    </div>
  )
}
