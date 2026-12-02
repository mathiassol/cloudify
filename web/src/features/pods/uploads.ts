// Upload queue for the pod file manager: XHR PUTs (for progress events),
// two at a time, with folder support via drag-and-drop entries.
import { useCallback, useRef, useState } from 'react'
import { API_BASE } from '../../lib/api'
import { podPath } from '../../lib/pods'

export interface UploadItem {
  id: number
  name: string
  /** Absolute target path in the pod. */
  target: string
  size: number
  loaded: number
  status: 'queued' | 'uploading' | 'done' | 'error' | 'canceled'
  error?: string
}

interface Job {
  item: UploadItem
  file: File
}

export interface PickedFile {
  file: File
  /** Path relative to the drop target, using '/' (e.g. "mods/sodium.jar"). */
  rel: string
}

export function joinPath(dir: string, rel: string): string {
  const base = dir.endsWith('/') ? dir.slice(0, -1) : dir
  return `${base}/${rel.replace(/^\/+/, '')}` || '/'
}

const CONCURRENCY = 2

export function useUploads(pod: string, onSettled: () => void) {
  const [items, setItems] = useState<UploadItem[]>([])
  const queue = useRef<Job[]>([])
  const active = useRef(new Map<number, XMLHttpRequest>())
  const seq = useRef(0)
  const settledTimer = useRef(0)

  const patch = (id: number, p: Partial<UploadItem>) => setItems((l) => l.map((it) => (it.id === id ? { ...it, ...p } : it)))

  const pump = useCallback(() => {
    while (active.current.size < CONCURRENCY && queue.current.length) {
      const job = queue.current.shift()!
      const { item, file } = job
      const xhr = new XMLHttpRequest()
      active.current.set(item.id, xhr)
      patch(item.id, { status: 'uploading' })
      xhr.open('PUT', `${API_BASE}${podPath(pod)}/files/content?path=${encodeURIComponent(item.target)}`)
      xhr.withCredentials = true
      xhr.setRequestHeader('X-Cloudify', '1')
      xhr.setRequestHeader('Content-Type', 'application/octet-stream')
      let last = 0
      xhr.upload.onprogress = (e) => {
        const now = performance.now()
        if (now - last < 120 && e.loaded < e.total) return
        last = now
        patch(item.id, { loaded: e.loaded })
      }
      const finish = (p: Partial<UploadItem>) => {
        active.current.delete(item.id)
        patch(item.id, p)
        pump()
        // Refresh the listing once things go quiet.
        window.clearTimeout(settledTimer.current)
        settledTimer.current = window.setTimeout(() => {
          if (active.current.size === 0) onSettled()
        }, 250)
      }
      xhr.onload = () => {
        if (xhr.status >= 200 && xhr.status < 300) finish({ status: 'done', loaded: item.size })
        else {
          let msg = `Upload failed (${xhr.status})`
          try {
            msg = JSON.parse(xhr.responseText)?.error?.message ?? msg
          } catch {
            /* not JSON */
          }
          finish({ status: 'error', error: msg })
        }
      }
      xhr.onerror = () => finish({ status: 'error', error: 'Network error' })
      xhr.onabort = () => finish({ status: 'canceled' })
      xhr.send(file)
    }
  }, [pod, onSettled])

  const add = useCallback(
    (dir: string, files: PickedFile[]) => {
      const jobs = files.map(({ file, rel }) => ({
        file,
        item: { id: ++seq.current, name: rel, target: joinPath(dir, rel), size: file.size, loaded: 0, status: 'queued' as const },
      }))
      queue.current.push(...jobs)
      setItems((l) => [...l, ...jobs.map((j) => j.item)])
      pump()
    },
    [pump],
  )

  const cancel = (id: number) => {
    const x = active.current.get(id)
    if (x) x.abort()
    else {
      queue.current = queue.current.filter((j) => j.item.id !== id)
      patch(id, { status: 'canceled' })
    }
  }

  const cancelAll = () => {
    for (const j of queue.current) patch(j.item.id, { status: 'canceled' })
    queue.current = []
    active.current.forEach((x) => x.abort())
  }

  const clearFinished = () => setItems((l) => l.filter((it) => it.status === 'queued' || it.status === 'uploading'))

  return { items, add, cancel, cancelAll, clearFinished }
}

/** Expands a drop (files and folders) into a flat list with relative paths. */
export async function filesFromDrop(dt: DataTransfer): Promise<PickedFile[]> {
  const entries = Array.from(dt.items ?? [])
    .map((i) => (i.kind === 'file' ? i.webkitGetAsEntry?.() : null))
    .filter((e): e is FileSystemEntry => !!e)
  if (!entries.length) return Array.from(dt.files).map((f) => ({ file: f, rel: f.name }))
  const out: PickedFile[] = []
  const walk = async (entry: FileSystemEntry, prefix: string): Promise<void> => {
    if (entry.isFile) {
      const file = await new Promise<File>((res, rej) => (entry as FileSystemFileEntry).file(res, rej))
      out.push({ file, rel: prefix + entry.name })
    } else if (entry.isDirectory) {
      const reader = (entry as FileSystemDirectoryEntry).createReader()
      for (;;) {
        const batch = await new Promise<FileSystemEntry[]>((res, rej) => reader.readEntries(res, rej))
        if (!batch.length) break
        for (const e of batch) await walk(e, `${prefix}${entry.name}/`)
      }
    }
  }
  for (const e of entries) await walk(e, '')
  return out
}

export function filesFromInput(list: FileList | null): PickedFile[] {
  return Array.from(list ?? []).map((f) => ({ file: f, rel: (f as File & { webkitRelativePath?: string }).webkitRelativePath || f.name }))
}
