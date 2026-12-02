import { createContext, useCallback, useContext, useMemo, useRef, useState, type ReactNode } from 'react'
import { IconCheck, IconClose, IconDanger, IconInfo, IconWarning } from '../icons'
import { errorMessage } from '../lib/api'
import { cx } from './cx'

export type ToastTone = 'neutral' | 'success' | 'warning' | 'danger'

export interface ToastInput {
  title: ReactNode
  description?: ReactNode
  tone?: ToastTone
  /** ms; 0 keeps it until dismissed. */
  duration?: number
}

interface ToastItem extends ToastInput {
  id: number
}

interface ToastApi {
  push: (t: ToastInput) => void
  success: (title: ReactNode, description?: ReactNode) => void
  error: (e: unknown, title?: ReactNode) => void
}

const ToastContext = createContext<ToastApi | null>(null)

const ICONS = { neutral: IconInfo, success: IconCheck, warning: IconWarning, danger: IconDanger }

export function ToastProvider({ children }: { children: ReactNode }) {
  const [items, setItems] = useState<ToastItem[]>([])
  const seq = useRef(0)

  const dismiss = useCallback((id: number) => setItems((l) => l.filter((t) => t.id !== id)), [])

  const push = useCallback(
    (t: ToastInput) => {
      const id = ++seq.current
      setItems((l) => [...l.slice(-3), { ...t, id }])
      const ms = t.duration ?? (t.tone === 'danger' ? 7000 : 4000)
      if (ms > 0) setTimeout(() => dismiss(id), ms)
    },
    [dismiss],
  )

  const api = useMemo<ToastApi>(
    () => ({
      push,
      success: (title, description) => push({ title, description, tone: 'success' }),
      error: (e, title) =>
        push(title ? { title, description: errorMessage(e), tone: 'danger' } : { title: errorMessage(e), tone: 'danger' }),
    }),
    [push],
  )

  return (
    <ToastContext.Provider value={api}>
      {children}
      <div className="toasts" role="region" aria-label="Notifications" aria-live="polite">
        {items.map((t) => {
          const Icon = ICONS[t.tone ?? 'neutral']
          return (
            <div key={t.id} className={cx('toast', t.tone && `toast--${t.tone}`)} role={t.tone === 'danger' ? 'alert' : 'status'}>
              <span className="toast__icon">
                <Icon size={20} />
              </span>
              <div className="grow">
                <div className="toast__title">{t.title}</div>
                {t.description && <div className="toast__desc">{t.description}</div>}
              </div>
              <button className="toast__close" onClick={() => dismiss(t.id)} aria-label="Dismiss">
                <IconClose size={18} />
              </button>
            </div>
          )
        })}
      </div>
    </ToastContext.Provider>
  )
}

export function useToast(): ToastApi {
  const v = useContext(ToastContext)
  if (!v) throw new Error('useToast outside ToastProvider')
  return v
}
