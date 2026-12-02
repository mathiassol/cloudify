import { useEffect, useRef, type ClipboardEvent, type KeyboardEvent } from 'react'
import { cx } from './cx'

/**
 * Segmented one-time-code input: auto-advance, backspace to previous cell,
 * paste anywhere fills all cells. Calls onComplete when every cell is filled.
 */
export function CodeInput({
  value,
  onChange,
  onComplete,
  length = 6,
  error,
  disabled,
  autoFocus = true,
  label = 'Verification code',
}: {
  value: string
  onChange: (v: string) => void
  onComplete?: (v: string) => void
  length?: number
  error?: boolean
  disabled?: boolean
  autoFocus?: boolean
  label?: string
}) {
  const refs = useRef<(HTMLInputElement | null)[]>([])
  // Latest value, readable synchronously from focus handlers fired before re-render.
  const valueRef = useRef(value)
  valueRef.current = value
  const cells = Array.from({ length }, (_, i) => value[i] ?? '')

  useEffect(() => {
    if (autoFocus) refs.current[Math.min(value.length, length - 1)]?.focus()
    // Focus once on mount only.
  }, [])

  // Re-focus the first cell after an error clears the value.
  useEffect(() => {
    if (value === '' && error) refs.current[0]?.focus()
  }, [value, error])

  const set = (next: string) => {
    const clean = next.replace(/\D/g, '').slice(0, length)
    valueRef.current = clean
    onChange(clean)
    if (clean.length === length) onComplete?.(clean)
    return clean
  }

  const onInput = (i: number, raw: string) => {
    const digits = raw.replace(/\D/g, '')
    if (!digits) return
    // Typing into a filled cell or autofill of the whole code into one cell.
    const cur = valueRef.current
    const next = (cur.slice(0, i) + digits + cur.slice(i + digits.length)).slice(0, length)
    const clean = set(next)
    refs.current[Math.min(i + digits.length, length - 1, clean.length)]?.focus()
  }

  const onKeyDown = (i: number, e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Backspace') {
      e.preventDefault()
      const cur = valueRef.current
      if (cur[i]) {
        set(cur.slice(0, i) + cur.slice(i + 1))
      } else if (i > 0) {
        set(cur.slice(0, i - 1) + cur.slice(i))
        refs.current[i - 1]?.focus()
      }
    } else if (e.key === 'ArrowLeft' && i > 0) {
      e.preventDefault()
      refs.current[i - 1]?.focus()
    } else if (e.key === 'ArrowRight' && i < length - 1) {
      e.preventDefault()
      refs.current[i + 1]?.focus()
    }
  }

  const onPaste = (e: ClipboardEvent<HTMLInputElement>) => {
    const digits = e.clipboardData.getData('text').replace(/\D/g, '')
    if (!digits) return
    e.preventDefault()
    const clean = set(digits)
    refs.current[Math.min(clean.length, length - 1)]?.focus()
  }

  return (
    <div className={cx('code-input', error && 'code-input--error')} role="group" aria-label={label}>
      {cells.map((c, i) => (
        <input
          key={i}
          ref={(el) => {
            refs.current[i] = el
          }}
          value={c}
          inputMode="numeric"
          autoComplete={i === 0 ? 'one-time-code' : 'off'}
          pattern="[0-9]*"
          maxLength={i === 0 ? length : 2}
          disabled={disabled}
          aria-label={`Digit ${i + 1} of ${length}`}
          aria-invalid={error || undefined}
          onChange={(e) => onInput(i, e.target.value.replace(c, '') || e.target.value)}
          onKeyDown={(e) => onKeyDown(i, e)}
          onPaste={onPaste}
          onFocus={(e) => {
            // Always fill left to right: jump to the first empty cell.
            const len = valueRef.current.length
            if (i > len) refs.current[len]?.focus()
            else e.target.select()
          }}
        />
      ))}
    </div>
  )
}
