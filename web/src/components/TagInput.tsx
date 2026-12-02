import { forwardRef, useState, type KeyboardEvent } from 'react'
import { IconClose } from '../icons'
import { cx } from './cx'

export interface TagInputProps {
  value: string[]
  onChange: (v: string[]) => void
  placeholder?: string
  id?: string
  mono?: boolean
  'aria-describedby'?: string
  'aria-invalid'?: boolean
}

/** Chip list input: Enter, comma or paste adds; Backspace on empty removes the last chip. */
export const TagInput = forwardRef<HTMLInputElement, TagInputProps>(function TagInput(
  { value, onChange, placeholder, id, mono = true, ...aria },
  ref,
) {
  const [draft, setDraft] = useState('')

  const add = (raw: string) => {
    const parts = raw
      .split(/[,\n]/)
      .map((s) => s.trim())
      .filter(Boolean)
    if (!parts.length) return
    const next = [...value]
    for (const p of parts) if (!next.includes(p)) next.push(p)
    onChange(next)
    setDraft('')
  }

  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if ((e.key === 'Enter' || e.key === ',' || e.key === 'Tab') && draft.trim()) {
      e.preventDefault()
      add(draft)
    } else if (e.key === 'Backspace' && !draft && value.length) {
      onChange(value.slice(0, -1))
    }
  }

  return (
    <div className={cx('tag-input', mono && 'tag-input--mono')} onClick={(e) => (e.currentTarget.querySelector('input') as HTMLInputElement)?.focus()}>
      {value.map((t) => (
        <span key={t} className="chip">
          {t}
          <button type="button" aria-label={`Remove ${t}`} onClick={() => onChange(value.filter((x) => x !== t))}>
            <IconClose size={14} />
          </button>
        </span>
      ))}
      <input
        ref={ref}
        id={id}
        value={draft}
        placeholder={value.length ? undefined : placeholder}
        onChange={(e) => {
          const v = e.target.value
          if (/[,\n]/.test(v)) add(v)
          else setDraft(v)
        }}
        onKeyDown={onKeyDown}
        onBlur={() => draft.trim() && add(draft)}
        onPaste={(e) => {
          const text = e.clipboardData.getData('text')
          if (/[,\n]/.test(text)) {
            e.preventDefault()
            add(draft + text)
          }
        }}
        autoCapitalize="off"
        autoComplete="off"
        spellCheck={false}
        {...aria}
      />
    </div>
  )
})
