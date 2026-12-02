import { useId, useRef, type ReactNode } from 'react'
import type { IconComponent } from '../icons'

export interface TabItem<K extends string = string> {
  key: K
  label: ReactNode
  hidden?: boolean
}

/** Underlined tab bar (roving focus with arrow keys). Render the panel yourself. */
export function Tabs<K extends string>({
  items,
  value,
  onChange,
  label,
}: {
  items: TabItem<K>[]
  value: K
  onChange: (k: K) => void
  label?: string
}) {
  const ref = useRef<HTMLDivElement>(null)
  const base = useId()
  const visible = items.filter((t) => !t.hidden)
  return (
    <div
      ref={ref}
      className="tabs"
      role="tablist"
      aria-label={label}
      onKeyDown={(e) => {
        const i = visible.findIndex((t) => t.key === value)
        let n = -1
        if (e.key === 'ArrowRight') n = (i + 1) % visible.length
        if (e.key === 'ArrowLeft') n = (i - 1 + visible.length) % visible.length
        if (n >= 0) {
          e.preventDefault()
          onChange(visible[n].key)
          ref.current?.querySelectorAll<HTMLElement>('[role="tab"]')[n]?.focus()
        }
      }}
    >
      {visible.map((t) => (
        <button
          key={t.key}
          id={`${base}-${t.key}`}
          type="button"
          role="tab"
          className="tabs__tab"
          aria-selected={t.key === value}
          tabIndex={t.key === value ? 0 : -1}
          onClick={() => onChange(t.key)}
        >
          {t.label}
        </button>
      ))}
    </div>
  )
}

/** Compact segmented control for 2–4 options. */
export function Segmented<K extends string>({
  options,
  value,
  onChange,
  label,
}: {
  options: { key: K; label: ReactNode; icon?: IconComponent }[]
  value: K
  onChange: (k: K) => void
  label?: string
}) {
  return (
    <div className="segmented" role="group" aria-label={label}>
      {options.map((o) => (
        <button key={o.key} type="button" aria-pressed={o.key === value} onClick={() => onChange(o.key)}>
          {o.icon && <o.icon size={16} />}
          {o.label}
        </button>
      ))}
    </div>
  )
}
