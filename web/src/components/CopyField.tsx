import { useEffect, useState } from 'react'
import { IconCopied, IconCopy } from '../icons'
import { copyText } from '../lib/format'
import { Button } from './Button'
import { cx } from './cx'

/** Monospace value with a copy button. */
export function CopyField({
  value,
  display,
  label = 'Copy',
  wrap,
  large,
  className,
}: {
  value: string
  /** Optional visual form of the value (e.g. grouped secret); `value` is what gets copied. */
  display?: string
  label?: string
  wrap?: boolean
  large?: boolean
  className?: string
}) {
  const copied = useCopied()
  return (
    <div className={cx('copy', wrap && 'copy--wrap', large && 'copy--lg', className)}>
      <code className="copy__value">{display ?? value}</code>
      <CopyButton value={value} label={label} state={copied} />
    </div>
  )
}

function useCopied() {
  const [copied, setCopied] = useState(false)
  useEffect(() => {
    if (!copied) return
    const t = setTimeout(() => setCopied(false), 1600)
    return () => clearTimeout(t)
  }, [copied])
  return { copied, setCopied }
}

export function CopyButton({
  value,
  label = 'Copy',
  withText,
  state,
}: {
  value: string
  label?: string
  withText?: boolean
  state?: ReturnType<typeof useCopied>
}) {
  const own = useCopied()
  const { copied, setCopied } = state ?? own
  return (
    <Button
      variant="ghost"
      size="sm"
      iconOnly={!withText}
      icon={copied ? IconCopied : IconCopy}
      aria-label={copied ? 'Copied' : label}
      title={copied ? 'Copied' : label}
      onClick={async () => setCopied(await copyText(value))}
    >
      {withText ? (copied ? 'Copied' : label) : undefined}
    </Button>
  )
}
