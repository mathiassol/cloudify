import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import type { IconComponent } from '../icons'
import { cx } from './cx'

export type MenuEntry =
  | {
      label: ReactNode
      icon?: IconComponent
      onSelect: () => void
      danger?: boolean
      checked?: boolean
      disabled?: boolean
      hidden?: boolean
    }
  | { separator: true; hidden?: boolean }
  | { heading: ReactNode; hidden?: boolean }

export interface MenuProps {
  /** Render prop for the trigger; spread `props` onto a button. */
  trigger: (props: {
    ref: (el: HTMLElement | null) => void
    onClick: () => void
    'aria-haspopup': 'menu'
    'aria-expanded': boolean
    'aria-controls': string
  }) => ReactNode
  items: MenuEntry[]
  align?: 'start' | 'end'
  /** Open upwards (e.g. account menu at the bottom of the sidebar). */
  placement?: 'bottom' | 'top'
  minWidth?: number
}

/** Dropdown menu with keyboard navigation, rendered in a portal. */
export function Menu({ trigger, items, align = 'end', placement = 'bottom', minWidth }: MenuProps) {
  const [open, setOpen] = useState(false)
  const [pos, setPos] = useState<{ top?: number; bottom?: number; left?: number; right?: number }>({})
  const triggerEl = useRef<HTMLElement | null>(null)
  const menuEl = useRef<HTMLDivElement>(null)
  const id = useId()

  const close = useCallback((refocus = true) => {
    setOpen(false)
    if (refocus) triggerEl.current?.focus()
  }, [])

  useLayoutEffect(() => {
    if (!open || !triggerEl.current) return
    const r = triggerEl.current.getBoundingClientRect()
    const vw = window.innerWidth
    const vh = window.innerHeight
    const next: typeof pos = {}
    if (placement === 'top') next.bottom = vh - r.top + 6
    else next.top = r.bottom + 6
    if (align === 'end') next.right = Math.max(8, vw - r.right)
    else next.left = Math.max(8, r.left)
    setPos(next)
  }, [open, align, placement])

  useEffect(() => {
    if (!open) return
    const first = menuEl.current?.querySelector<HTMLElement>('[role^="menuitem"]:not([disabled])')
    first?.focus()
    const onDown = (e: MouseEvent) => {
      const t = e.target as Node
      if (!menuEl.current?.contains(t) && !triggerEl.current?.contains(t)) close(false)
    }
    // Scroll events are delivered a frame late: ignore the ones caused by
    // scrolling the trigger into view just before it was clicked.
    const openedAt = performance.now()
    const onScroll = (e: Event) => {
      if (performance.now() - openedAt < 150) return
      if (!menuEl.current?.contains(e.target as Node)) close(false)
    }
    document.addEventListener('mousedown', onDown)
    window.addEventListener('resize', onScroll)
    window.addEventListener('scroll', onScroll, true)
    return () => {
      document.removeEventListener('mousedown', onDown)
      window.removeEventListener('resize', onScroll)
      window.removeEventListener('scroll', onScroll, true)
    }
  }, [open, close])

  const onKeyDown = (e: React.KeyboardEvent) => {
    const els = Array.from(menuEl.current?.querySelectorAll<HTMLElement>('[role^="menuitem"]:not([disabled])') ?? [])
    const i = els.indexOf(document.activeElement as HTMLElement)
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      els[(i + 1) % els.length]?.focus()
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      els[(i - 1 + els.length) % els.length]?.focus()
    } else if (e.key === 'Home') {
      e.preventDefault()
      els[0]?.focus()
    } else if (e.key === 'End') {
      e.preventDefault()
      els[els.length - 1]?.focus()
    } else if (e.key === 'Escape') {
      e.preventDefault()
      close()
    } else if (e.key === 'Tab') {
      close(false)
    }
  }

  return (
    <>
      {trigger({
        ref: (el) => {
          triggerEl.current = el
        },
        onClick: () => setOpen((o) => !o),
        'aria-haspopup': 'menu',
        'aria-expanded': open,
        'aria-controls': id,
      })}
      {open &&
        createPortal(
          <div ref={menuEl} id={id} role="menu" className="menu" style={{ ...pos, minWidth }} onKeyDown={onKeyDown}>
            {items
              .filter((it) => !it.hidden)
              .map((it, idx) => {
                if ('separator' in it) return <div key={idx} className="menu__sep" role="separator" />
                if ('heading' in it)
                  return (
                    <div key={idx} className="menu__label">
                      {it.heading}
                    </div>
                  )
                const Icon = it.icon
                return (
                  <button
                    key={idx}
                    type="button"
                    role={it.checked !== undefined ? 'menuitemradio' : 'menuitem'}
                    aria-checked={it.checked}
                    disabled={it.disabled}
                    className={cx('menu__item', it.danger && 'menu__item--danger')}
                    onClick={() => {
                      close()
                      it.onSelect()
                    }}
                  >
                    {Icon && <Icon size={18} />}
                    <span className="grow">{it.label}</span>
                  </button>
                )
              })}
          </div>,
          document.body,
        )}
    </>
  )
}
