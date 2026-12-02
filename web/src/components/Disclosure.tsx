import { useId, useState, type ReactNode } from 'react'
import { IconChevronDown } from '../icons'
import { cx } from './cx'

/** Quiet expandable section ("More options", "Rendered spec"). */
export function Disclosure({
  summary,
  hint,
  defaultOpen,
  children,
  className,
}: {
  summary: ReactNode
  hint?: ReactNode
  defaultOpen?: boolean
  children: ReactNode
  className?: string
}) {
  const [open, setOpen] = useState(!!defaultOpen)
  const id = useId()
  return (
    <div className={cx('disclosure', open && 'is-open', className)}>
      <button type="button" className="disclosure__btn" aria-expanded={open} aria-controls={id} onClick={() => setOpen((o) => !o)}>
        <IconChevronDown size={16} className="disclosure__chev" />
        <span className="disclosure__summary">{summary}</span>
        {hint && <span className="disclosure__hint">{hint}</span>}
      </button>
      {open && (
        <div className="disclosure__body" id={id}>
          {children}
        </div>
      )}
    </div>
  )
}
