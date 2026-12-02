import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState, type KeyboardEvent } from 'react'
import { useSearchParams } from 'react-router'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Button, Dialog, EmptyState, Field, Input, Menu, SkeletonText, cx, useConfirm, useToast } from '../../components'
import {
  IconChevronRight,
  IconClose,
  IconDownload,
  IconEdit,
  IconFile,
  IconFileCode,
  IconFolder,
  IconFolderAdd,
  IconInfo,
  IconMore,
  IconRefresh,
  IconTrash,
  IconUpload,
  IconWarning,
} from '../../icons'
import { api, API_BASE, ApiError, errorMessage } from '../../lib/api'
import { relativeTime, formatDateTime } from '../../lib/format'
import { formatBytes, podPath, wk } from '../../lib/pods'
import { useAuthz } from '../../lib/session'
import type { FileEntry, FileListing, Pod } from '../../lib/workloads'
import { filesFromDrop, filesFromInput, joinPath, useUploads, type UploadItem } from './uploads'

const FileEditor = lazy(() => import('./FileEditor'))

const TEXT_EXT =
  /\.(txt|md|markdown|json|json5|ya?ml|toml|ini|cfg|conf|properties|env|js|mjs|cjs|ts|tsx|jsx|py|sh|bash|zsh|html?|css|scss|xml|csv|log|sql|go|rs|java|kt|lua|rb|php|c|h|cpp|hpp|mcmeta|lang|service|dockerfile|gitignore|editorconfig|nginx)$/i
const TEXT_NAMES = /^(dockerfile|makefile|caddyfile|eula\.txt|ops\.json|whitelist\.json|\.env.*|readme.*|license.*)$/i
const MAX_EDIT = 2 * 1024 * 1024

export function isEditable(e: FileEntry): boolean {
  return !e.dir && e.size <= MAX_EDIT && (TEXT_EXT.test(e.name) || TEXT_NAMES.test(e.name) || !e.name.includes('.'))
}

function parentOf(p: string): string {
  if (p === '/' || !p) return '/'
  const i = p.replace(/\/+$/, '').lastIndexOf('/')
  return i <= 0 ? '/' : p.slice(0, i)
}

function downloadUrl(pod: string, path: string) {
  return `${API_BASE}${podPath(pod)}/files/content?path=${encodeURIComponent(path)}&download=1`
}

export function FilesTab({ pod }: { pod: Pod }) {
  const authz = useAuthz()
  const res = `pod:${pod.name}`
  const canWrite = authz.can('pods.files.write', res)
  const [params, setParams] = useSearchParams()
  const path = params.get('path') || '/'
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [selected, setSelected] = useState<Set<string>>(new Set())
  const [editing, setEditing] = useState<FileEntry | null>(null)
  const [renaming, setRenaming] = useState<FileEntry | null>(null)
  const [mkdir, setMkdir] = useState(false)
  const [dragging, setDragging] = useState(false)
  const dragDepth = useRef(0)
  const fileInput = useRef<HTMLInputElement>(null)
  const folderInput = useRef<HTMLInputElement>(null)
  const listRef = useRef<HTMLUListElement>(null)

  const listing = useQuery({
    queryKey: wk.files(pod.name, path),
    queryFn: () => api<FileListing>(`${podPath(pod.name)}/files`, { query: { path } }),
    retry: false,
    placeholderData: (prev) => prev,
  })

  const refresh = useCallback(() => qc.invalidateQueries({ queryKey: ['pods', pod.name, 'files'] }), [qc, pod.name])
  const uploads = useUploads(pod.name, refresh)

  // A pod that just started or stopped exposes a different filesystem view.
  const running = pod.status.phase === 'running'
  useEffect(() => {
    refresh()
  }, [running, refresh])

  useEffect(() => setSelected(new Set()), [path])

  const go = (p: string) => {
    const next = new URLSearchParams(params)
    next.set('tab', 'files')
    if (p === '/') next.delete('path')
    else next.set('path', p)
    setParams(next, { replace: false })
  }

  const entries = listing.data?.entries ?? []
  const volumesOnly = listing.data?.volumesOnly
  const allSelected = entries.length > 0 && entries.every((e) => selected.has(e.path))
  const selectedEntries = entries.filter((e) => selected.has(e.path))

  const open = (e: FileEntry) => {
    if (e.dir) go(e.path)
    else if (isEditable(e)) setEditing(e)
    else window.location.href = downloadUrl(pod.name, e.path)
  }

  const removeEntries = (list: FileEntry[]) => {
    const deletable = list.filter((e) => !e.virtual)
    if (!deletable.length) return
    confirm({
      title: deletable.length === 1 ? `Delete ${deletable[0].name}?` : `Delete ${deletable.length} items?`,
      description: deletable.some((e) => e.dir) ? 'Folders are deleted with everything inside them. This can’t be undone.' : 'This can’t be undone.',
      confirmLabel: 'Delete',
      onConfirm: async () => {
        for (const e of deletable) await api(`${podPath(pod.name)}/files`, { method: 'DELETE', query: { path: e.path } })
        setSelected(new Set())
        await refresh()
        toast.success(deletable.length === 1 ? `Deleted ${deletable[0].name}` : `Deleted ${deletable.length} items`)
      },
    })
  }

  const onListKey = (e: KeyboardEvent<HTMLUListElement>) => {
    const rows = Array.from(listRef.current?.querySelectorAll<HTMLElement>('[data-row]') ?? [])
    const i = rows.indexOf(document.activeElement as HTMLElement)
    const entry = i >= 0 ? entries[i] : undefined
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      rows[Math.min(rows.length - 1, Math.max(0, i + (e.key === 'ArrowDown' ? 1 : -1)))]?.focus()
    } else if (e.key === 'Home') {
      e.preventDefault()
      rows[0]?.focus()
    } else if (e.key === 'End') {
      e.preventDefault()
      rows[rows.length - 1]?.focus()
    } else if (e.key === 'Enter' && entry) {
      e.preventDefault()
      open(entry)
    } else if (e.key === ' ' && entry) {
      e.preventDefault()
      toggle(entry.path)
    } else if ((e.key === 'Delete' || (e.key === 'Backspace' && (e.metaKey || e.ctrlKey))) && canWrite) {
      e.preventDefault()
      removeEntries(selectedEntries.length ? selectedEntries : entry ? [entry] : [])
    } else if (e.key === 'Backspace' || (e.key === 'ArrowUp' && e.altKey)) {
      e.preventDefault()
      if (path !== '/') go(parentOf(path))
    } else if (e.key.toLowerCase() === 'a' && (e.metaKey || e.ctrlKey)) {
      e.preventDefault()
      setSelected(new Set(entries.map((x) => x.path)))
    } else if (e.key === 'F2' && entry && canWrite && !entry.virtual) {
      e.preventDefault()
      setRenaming(entry)
    }
  }

  const toggle = (p: string) =>
    setSelected((s) => {
      const n = new Set(s)
      if (n.has(p)) n.delete(p)
      else n.add(p)
      return n
    })

  const crumbs = useMemo(() => {
    const parts = path.split('/').filter(Boolean)
    return parts.map((name, i) => ({ name, path: '/' + parts.slice(0, i + 1).join('/') }))
  }, [path])

  if (editing)
    return (
      <Suspense fallback={<div className="tool"><div className="tool__body" style={{ padding: 24 }}><SkeletonText lines={6} /></div></div>}>
        <FileEditor pod={pod} entry={editing} readOnly={!canWrite} onClose={() => setEditing(null)} onSaved={refresh} />
      </Suspense>
    )

  const err = listing.error
  const unavailable = err instanceof ApiError && err.code === 'unavailable'

  return (
    <div
      className={cx('tool', 'files', dragging && 'is-dragging')}
      onDragEnter={(e) => {
        if (!canWrite || !e.dataTransfer.types.includes('Files')) return
        e.preventDefault()
        dragDepth.current++
        setDragging(true)
      }}
      onDragOver={(e) => {
        if (!canWrite || !e.dataTransfer.types.includes('Files')) return
        e.preventDefault()
        e.dataTransfer.dropEffect = 'copy'
      }}
      onDragLeave={() => {
        if (--dragDepth.current <= 0) {
          dragDepth.current = 0
          setDragging(false)
        }
      }}
      onDrop={async (e) => {
        if (!canWrite) return
        e.preventDefault()
        dragDepth.current = 0
        setDragging(false)
        const files = await filesFromDrop(e.dataTransfer)
        if (files.length) uploads.add(path, files)
      }}
    >
      <div className="tool__bar files__bar">
        <nav className="crumbs" aria-label="Folder path">
          <button type="button" className="crumbs__item" onClick={() => go('/')} aria-current={path === '/' ? 'location' : undefined}>
            {pod.name}
          </button>
          {crumbs.map((c, i) => (
            <span key={c.path} className="crumbs__seg">
              <IconChevronRight size={14} className="crumbs__sep" />
              <button type="button" className="crumbs__item" onClick={() => go(c.path)} aria-current={i === crumbs.length - 1 ? 'location' : undefined}>
                {c.name}
              </button>
            </span>
          ))}
        </nav>
        <div className="grow" />
        {selectedEntries.length > 0 ? (
          <>
            <span className="muted tnum" style={{ fontSize: 13 }}>
              {selectedEntries.length} selected
            </span>
            {selectedEntries.length === 1 && !selectedEntries[0].dir && (
              <a className="btn btn--ghost btn--sm" href={downloadUrl(pod.name, selectedEntries[0].path)}>
                <IconDownload size={16} />
                <span className="btn__label">Download</span>
              </a>
            )}
            {canWrite && (
              <Button size="sm" variant="danger" icon={IconTrash} onClick={() => removeEntries(selectedEntries)}>
                Delete
              </Button>
            )}
            <Button size="sm" variant="ghost" iconOnly icon={IconClose} aria-label="Clear selection" onClick={() => setSelected(new Set())} />
          </>
        ) : (
          <>
            {canWrite && !unavailable && (
              <>
                <Menu
                  trigger={(t) => (
                    <Button {...t} size="sm" icon={IconUpload}>
                      Upload
                    </Button>
                  )}
                  items={[
                    { label: 'Upload files', icon: IconFile, onSelect: () => fileInput.current?.click() },
                    { label: 'Upload a folder', icon: IconFolder, onSelect: () => folderInput.current?.click() },
                  ]}
                />
                <Button size="sm" variant="ghost" iconOnly icon={IconFolderAdd} aria-label="New folder" title="New folder" onClick={() => setMkdir(true)} />
              </>
            )}
            <Button size="sm" variant="ghost" iconOnly icon={IconRefresh} aria-label="Refresh" title="Refresh" onClick={() => refresh()} />
          </>
        )}
        <input ref={fileInput} type="file" multiple hidden onChange={(e) => (uploads.add(path, filesFromInput(e.target.files)), (e.target.value = ''))} />
        <input
          ref={folderInput}
          type="file"
          hidden
          {...({ webkitdirectory: '', directory: '' } as Record<string, string>)}
          onChange={(e) => (uploads.add(path, filesFromInput(e.target.files)), (e.target.value = ''))}
        />
      </div>

      {volumesOnly && (
        <div className="files__notice">
          <IconInfo size={16} />
          <span>
            {running
              ? 'This pod’s filesystem can’t be opened directly, so only its volumes are shown.'
              : 'The pod isn’t running, so only its volumes are shown. Start it to browse everything.'}
          </span>
        </div>
      )}

      <div className="tool__body files__body">
        {listing.isPending ? (
          <div style={{ padding: 24 }}>
            <SkeletonText lines={5} />
          </div>
        ) : err && !listing.data ? (
          <EmptyState
            compact
            icon={unavailable ? IconFolder : IconWarning}
            title={unavailable ? 'Files aren’t available right now' : 'Could not open this folder'}
            description={
              unavailable
                ? running
                  ? errorMessage(err)
                  : 'The pod isn’t running and has no volumes to browse. Start it to see its files.'
                : errorMessage(err)
            }
            actions={path !== '/' && <Button onClick={() => go(parentOf(path))}>Go up</Button>}
          />
        ) : (
          <>
            <div className="files__head" aria-hidden>
              <span className="files__check">
                <input
                  type="checkbox"
                  className="files__cb"
                  checked={allSelected}
                  onChange={() => setSelected(allSelected ? new Set() : new Set(entries.map((x) => x.path)))}
                  aria-label="Select all"
                  tabIndex={-1}
                />
              </span>
              <span className="grow">Name</span>
              <span className="files__size">Size</span>
              <span className="files__time">Modified</span>
              <span className="files__menu" />
            </div>
            <ul ref={listRef} className="files__list" role="listbox" aria-multiselectable aria-label={`Contents of ${path}`} onKeyDown={onListKey}>
              {path !== '/' && (
                <li className="files__row files__row--up">
                  <span className="files__check" />
                  <button type="button" className="files__name" onClick={() => go(parentOf(path))}>
                    <IconFolder size={18} className="files__icon" />
                    <span>..</span>
                  </button>
                </li>
              )}
              {entries.map((e) => {
                const sel = selected.has(e.path)
                const Icon = e.dir ? IconFolder : isEditable(e) ? IconFileCode : IconFile
                return (
                  <li
                    key={e.path}
                    data-row
                    tabIndex={0}
                    role="option"
                    aria-selected={sel}
                    className={cx('files__row', sel && 'is-selected')}
                    onDoubleClick={() => open(e)}
                  >
                    <span className="files__check">
                      <input
                        type="checkbox"
                        className="files__cb"
                        checked={sel}
                        onChange={() => toggle(e.path)}
                        aria-label={`Select ${e.name}`}
                        tabIndex={-1}
                      />
                    </span>
                    <button type="button" className="files__name" onClick={() => open(e)} tabIndex={-1} title={e.path}>
                      <Icon size={18} className={cx('files__icon', e.dir && 'is-dir')} />
                      <span className="truncate">{e.name}</span>
                      {e.link && <span className="subtle">(link)</span>}
                      <span className="files__mobile-meta">{e.dir ? '' : formatBytes(e.size)}</span>
                    </button>
                    <span className="files__size tnum">{e.dir ? '' : formatBytes(e.size)}</span>
                    <span className="files__time" title={formatDateTime(e.modTime)}>
                      {e.virtual ? 'Volume' : relativeTime(e.modTime)}
                    </span>
                    <span className="files__menu">
                      <Menu
                        trigger={(t) => <Button {...t} variant="ghost" size="sm" iconOnly icon={IconMore} aria-label={`Actions for ${e.name}`} tabIndex={-1} />}
                        items={[
                          { label: e.dir ? 'Open' : isEditable(e) ? (canWrite ? 'Edit' : 'View') : 'Download', icon: e.dir ? IconFolder : isEditable(e) ? IconEdit : IconDownload, onSelect: () => open(e) },
                          { label: 'Open as text', icon: IconFileCode, onSelect: () => setEditing(e), hidden: e.dir || isEditable(e) || e.size > MAX_EDIT },
                          { label: 'Download', icon: IconDownload, onSelect: () => (window.location.href = downloadUrl(pod.name, e.path)), hidden: e.dir || !isEditable(e) },
                          { separator: true, hidden: !canWrite || e.virtual },
                          { label: 'Rename', icon: IconEdit, onSelect: () => setRenaming(e), hidden: !canWrite || e.virtual },
                          { label: 'Delete', icon: IconTrash, danger: true, onSelect: () => removeEntries([e]), hidden: !canWrite || e.virtual },
                        ]}
                      />
                    </span>
                  </li>
                )
              })}
              {entries.length === 0 && (
                <li className="files__empty">
                  {canWrite ? 'This folder is empty. Drop files here to upload them.' : 'This folder is empty.'}
                </li>
              )}
            </ul>
          </>
        )}
        {dragging && (
          <div className="files__drop">
            <IconUpload size={28} />
            <strong>Drop to upload</strong>
            <span className="mono">{path}</span>
          </div>
        )}
      </div>

      {uploads.items.length > 0 && <UploadTray items={uploads.items} onCancel={uploads.cancel} onCancelAll={uploads.cancelAll} onClear={uploads.clearFinished} />}

      {mkdir && (
        <NameDialog
          title="New folder"
          label="Folder name"
          submit="Create folder"
          onClose={() => setMkdir(false)}
          onSubmit={async (name) => {
            await api(`${podPath(pod.name)}/files/mkdir`, { method: 'POST', body: { path: joinPath(path, name) } })
            await refresh()
            toast.success('Folder created', name)
          }}
        />
      )}
      {renaming && (
        <NameDialog
          title={`Rename ${renaming.name}`}
          label="New name"
          submit="Rename"
          initial={renaming.name}
          onClose={() => setRenaming(null)}
          onSubmit={async (name) => {
            await api(`${podPath(pod.name)}/files/rename`, { method: 'POST', body: { from: renaming.path, to: joinPath(parentOf(renaming.path), name) } })
            await refresh()
            toast.success('Renamed', name)
          }}
        />
      )}
      {confirmNode}
    </div>
  )
}

function NameDialog({
  title,
  label,
  submit,
  initial = '',
  onClose,
  onSubmit,
}: {
  title: string
  label: string
  submit: string
  initial?: string
  onClose: () => void
  onSubmit: (name: string) => Promise<void>
}) {
  const [name, setName] = useState(initial)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const toast = useToast()
  const invalid = !name.trim() ? 'Enter a name.' : /[/\\]/.test(name) || name === '.' || name === '..' ? 'Names can’t contain slashes.' : null
  return (
    <Dialog
      open
      onClose={() => !busy && onClose()}
      title={title}
      dismissible={!busy}
      onSubmit={async () => {
        if (invalid) return setError(invalid)
        setBusy(true)
        try {
          await onSubmit(name.trim())
          onClose()
        } catch (e) {
          toast.error(e)
        } finally {
          setBusy(false)
        }
      }}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={busy}>
            {submit}
          </Button>
        </>
      }
    >
      <Field label={label} error={error}>
        <Input
          mono
          autoFocus
          autoComplete="off"
          spellCheck={false}
          value={name}
          onChange={(e) => {
            setName(e.target.value)
            setError(null)
          }}
          onFocus={(e) => {
            // Select the base name, not the extension.
            const dot = e.target.value.lastIndexOf('.')
            e.target.setSelectionRange(0, dot > 0 ? dot : e.target.value.length)
          }}
        />
      </Field>
    </Dialog>
  )
}

function UploadTray({
  items,
  onCancel,
  onCancelAll,
  onClear,
}: {
  items: UploadItem[]
  onCancel: (id: number) => void
  onCancelAll: () => void
  onClear: () => void
}) {
  const [open, setOpen] = useState(true)
  const total = items.reduce((a, it) => a + (it.status === 'canceled' ? 0 : it.size), 0)
  const loaded = items.reduce((a, it) => a + (it.status === 'canceled' ? 0 : it.status === 'done' ? it.size : it.loaded), 0)
  const busy = items.some((it) => it.status === 'queued' || it.status === 'uploading')
  const failed = items.filter((it) => it.status === 'error').length
  const done = items.filter((it) => it.status === 'done').length
  return (
    <div className="uploads" role="region" aria-label="Uploads">
      <div className="uploads__head">
        <button type="button" className="uploads__toggle" onClick={() => setOpen((o) => !o)} aria-expanded={open}>
          <IconUpload size={16} />
          <span className="grow" style={{ textAlign: 'left' }}>
            {busy ? `Uploading ${done + 1} of ${items.filter((i) => i.status !== 'canceled').length}` : failed ? `${failed} upload${failed > 1 ? 's' : ''} failed` : 'Uploads finished'}
          </span>
          <span className="tnum muted">
            {formatBytes(loaded)} / {formatBytes(total)}
          </span>
        </button>
        {busy ? (
          <Button size="sm" variant="ghost" onClick={onCancelAll}>
            Cancel all
          </Button>
        ) : (
          <Button size="sm" variant="ghost" onClick={onClear}>
            Clear
          </Button>
        )}
      </div>
      <div className="uploads__bar">
        <span style={{ width: `${total ? (loaded / total) * 100 : 100}%` }} className={failed && !busy ? 'is-error' : undefined} />
      </div>
      {open && (
        <ul className="uploads__list">
          {items
            .slice()
            .reverse()
            .slice(0, 200)
            .map((it) => (
              <li key={it.id} className={`is-${it.status}`}>
                <span className="mono truncate grow" title={it.target}>
                  {it.name}
                </span>
                <span className="uploads__state tnum">
                  {it.status === 'uploading'
                    ? `${Math.round((it.loaded / Math.max(1, it.size)) * 100)}%`
                    : it.status === 'queued'
                      ? 'Waiting'
                      : it.status === 'done'
                        ? formatBytes(it.size)
                        : it.status === 'canceled'
                          ? 'Canceled'
                          : it.error}
                </span>
                {(it.status === 'queued' || it.status === 'uploading') && (
                  <button type="button" className="uploads__x" aria-label={`Cancel ${it.name}`} onClick={() => onCancel(it.id)}>
                    <IconClose size={14} />
                  </button>
                )}
              </li>
            ))}
        </ul>
      )}
    </div>
  )
}

