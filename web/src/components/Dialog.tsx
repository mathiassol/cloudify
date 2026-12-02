import { useEffect, useId, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { IconClose } from '../icons'
import { Button, type ButtonVariant } from './Button'
import { useToast } from './Toast'
import { cx } from './cx'

export interface DialogProps {
  open: boolean
  onClose: () => void
  title: ReactNode
  description?: ReactNode
  children?: ReactNode
  footer?: ReactNode
  wide?: boolean
  /** Wrap body + footer in a <form>; Enter submits. */
  onSubmit?: (e: FormEvent<HTMLFormElement>) => void
  /** Prevent closing via Esc/backdrop (e.g. while saving or for show-once secrets). */
  dismissible?: boolean
  className?: string
}

/** Modal dialog built on <dialog> (native focus trap, Esc, top layer). */
export function Dialog({ open, onClose, title, description, children, footer, wide, onSubmit, dismissible = true, className }: DialogProps) {
  const ref = useRef<HTMLDialogElement>(null)
  const titleId = useId()

  useEffect(() => {
    const d = ref.current
    if (!d) return
    if (open && !d.open) d.showModal()
    if (!open && d.open) d.close()
  }, [open])

  const content = (
    <>
      <div className="dialog__body">{children}</div>
      {footer && <div className="dialog__foot">{footer}</div>}
    </>
  )

  return (
    <dialog
      ref={ref}
      className={cx('dialog', wide && 'dialog--wide', className)}
      onCancel={(e) => {
        e.preventDefault()
        if (dismissible) onClose()
      }}
      onMouseDown={(e) => {
        // Backdrop click: the event target is the <dialog> itself.
        if (dismissible && e.target === ref.current) onClose()
      }}
      aria-labelledby={titleId}
    >
      {open && (
        <>
          <div className="dialog__head">
            <div className="grow">
              <h2 className="dialog__title" id={titleId}>
                {title}
              </h2>
              {description && <p className="dialog__desc">{description}</p>}
            </div>
            {dismissible && <Button variant="ghost" size="sm" iconOnly icon={IconClose} aria-label="Close" onClick={onClose} />}
          </div>
          {onSubmit ? (
            <form
              onSubmit={(e) => {
                e.preventDefault()
                onSubmit(e)
              }}
              style={{ display: 'contents' }}
            >
              {content}
            </form>
          ) : (
            content
          )}
        </>
      )}
    </dialog>
  )
}

export interface ConfirmOptions {
  title: ReactNode
  description?: ReactNode
  confirmLabel?: string
  cancelLabel?: string
  variant?: ButtonVariant
  /** Runs on confirm; the dialog shows a spinner and stays open until it settles. */
  onConfirm: () => Promise<unknown> | unknown
  children?: ReactNode
}

export function ConfirmDialog({
  open,
  onClose,
  title,
  description,
  confirmLabel = 'Confirm',
  cancelLabel = 'Cancel',
  variant = 'danger',
  onConfirm,
  children,
}: ConfirmOptions & { open: boolean; onClose: () => void }) {
  const [busy, setBusy] = useState(false)
  const toast = useToast()
  return (
    <Dialog
      open={open}
      onClose={() => !busy && onClose()}
      title={title}
      description={description}
      dismissible={!busy}
      onSubmit={async () => {
        setBusy(true)
        try {
          await onConfirm()
          onClose()
        } catch (e) {
          toast.error(e) // keep the dialog open so the person can retry
        } finally {
          setBusy(false)
        }
      }}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={busy}>
            {cancelLabel}
          </Button>
          <Button type="submit" variant={variant} loading={busy} autoFocus>
            {confirmLabel}
          </Button>
        </>
      }
    >
      {children}
    </Dialog>
  )
}

/** Hook for imperative confirmations: `const [confirm, node] = useConfirm()`. */
export function useConfirm(): [(o: ConfirmOptions) => void, ReactNode] {
  const [opts, setOpts] = useState<ConfirmOptions | null>(null)
  const [open, setOpen] = useState(false)
  const node = opts ? <ConfirmDialog {...opts} open={open} onClose={() => setOpen(false)} /> : null
  return [
    (o) => {
      setOpts(o)
      setOpen(true)
    },
    node,
  ]
}
