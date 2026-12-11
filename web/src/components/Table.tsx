import type { Key, ReactNode } from 'react'
import { Skeleton } from './Skeleton'
import { cx } from './cx'

export interface Column<T> {
  key: string
  header: ReactNode
  render: (row: T) => ReactNode
  /** Label shown beside the value in the stacked mobile layout (defaults to header). */
  mobileLabel?: string
  /** The row's headline cell: spans the full width on mobile. */
  primary?: boolean
  /** Right-aligned action cell (buttons / menus). */
  actions?: boolean
  hideOnMobile?: boolean
  width?: string | number
  className?: string
}

export interface TableProps<T> {
  columns: Column<T>[]
  rows: T[] | undefined
  rowKey: (row: T) => Key
  onRowClick?: (row: T) => void
  loading?: boolean
  empty?: ReactNode
  /** Accessible caption (visually hidden). */
  caption?: string
  className?: string
}

/** Data table that collapses into stacked rows below 720px. */
export function Table<T>({ columns, rows, rowKey, onRowClick, loading, empty, caption, className }: TableProps<T>) {
  if (!loading && rows && rows.length === 0 && empty) return <>{empty}</>
  return (
    // Focusable so keyboard users can scroll a wide table sideways.
    <div className="table-wrap" tabIndex={0} role="region" aria-label={caption ?? 'Table'}>
      <table className={cx('table', 'table--stack', className)}>
        {caption && <caption className="sr-only">{caption}</caption>}
        <thead>
          <tr>
            {columns.map((c) => (
              <th key={c.key} style={c.width ? { width: c.width } : undefined} className={cx(c.actions && 'cell-actions', c.className)}>
                {c.actions ? <span className="sr-only">{c.header || 'Actions'}</span> : c.header}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {loading || !rows
            ? Array.from({ length: 3 }, (_, i) => (
                <tr key={i}>
                  {columns.map((c) => (
                    <td key={c.key} className={cx(c.primary && 'cell-primary', c.actions && 'cell-actions')}>
                      {!c.actions && <Skeleton width={c.primary ? 160 : 80} height={12} />}
                    </td>
                  ))}
                </tr>
              ))
            : rows.map((row) => (
                <tr
                  key={rowKey(row)}
                  className={onRowClick ? 'is-clickable' : undefined}
                  onClick={
                    onRowClick
                      ? (e) => {
                          // Ignore clicks on interactive children (menus, buttons, links).
                          if ((e.target as HTMLElement).closest('button, a, input, [role="menu"]')) return
                          onRowClick(row)
                        }
                      : undefined
                  }
                >
                  {columns.map((c) => (
                    <td
                      key={c.key}
                      data-label={c.mobileLabel ?? (typeof c.header === 'string' ? c.header : '')}
                      className={cx(c.primary && 'cell-primary', c.actions && 'cell-actions', c.hideOnMobile && 'hide-mobile', c.className)}
                    >
                      {c.render(row)}
                    </td>
                  ))}
                </tr>
              ))}
        </tbody>
      </table>
    </div>
  )
}
