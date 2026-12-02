import { useEffect, useRef, useState } from 'react'
import { EditorView, basicSetup } from 'codemirror'
import { Compartment, EditorState, type Extension } from '@codemirror/state'
import { keymap } from '@codemirror/view'
import { HighlightStyle, StreamLanguage, syntaxHighlighting } from '@codemirror/language'
import { tags as t } from '@lezer/highlight'
import { json } from '@codemirror/lang-json'
import { yaml } from '@codemirror/lang-yaml'
import { javascript } from '@codemirror/lang-javascript'
import { python } from '@codemirror/lang-python'
import { markdown } from '@codemirror/lang-markdown'
import { html } from '@codemirror/lang-html'
import { css } from '@codemirror/lang-css'
import { toml } from '@codemirror/legacy-modes/mode/toml'
import { shell } from '@codemirror/legacy-modes/mode/shell'
import { properties } from '@codemirror/legacy-modes/mode/properties'
import { Button, EmptyState, SkeletonText, useConfirm, useToast } from '../../components'
import { IconBack, IconDownload, IconSave, IconWarning } from '../../icons'
import { API_BASE, ApiError, errorMessage } from '../../lib/api'
import { formatBytes, podPath } from '../../lib/pods'
import { useResolvedTheme } from '../../lib/theme'
import type { FileEntry, Pod } from '../../lib/workloads'

function languageFor(name: string): { ext: Extension; label: string } | null {
  const n = name.toLowerCase()
  const ext = n.includes('.') ? n.slice(n.lastIndexOf('.') + 1) : n
  switch (ext) {
    case 'json':
    case 'json5':
    case 'mcmeta':
      return { ext: json(), label: 'JSON' }
    case 'yml':
    case 'yaml':
      return { ext: yaml(), label: 'YAML' }
    case 'toml':
      return { ext: StreamLanguage.define(toml), label: 'TOML' }
    case 'properties':
    case 'ini':
    case 'cfg':
    case 'conf':
    case 'env':
    case 'lang':
      return { ext: StreamLanguage.define(properties), label: 'Properties' }
    case 'js':
    case 'mjs':
    case 'cjs':
    case 'jsx':
      return { ext: javascript({ jsx: true }), label: 'JavaScript' }
    case 'ts':
    case 'tsx':
      return { ext: javascript({ typescript: true, jsx: ext === 'tsx' }), label: 'TypeScript' }
    case 'py':
      return { ext: python(), label: 'Python' }
    case 'sh':
    case 'bash':
    case 'zsh':
      return { ext: StreamLanguage.define(shell), label: 'Shell' }
    case 'md':
    case 'markdown':
      return { ext: markdown(), label: 'Markdown' }
    case 'html':
    case 'htm':
      return { ext: html(), label: 'HTML' }
    case 'css':
    case 'scss':
      return { ext: css(), label: 'CSS' }
    default:
      if (/^\.env/.test(n)) return { ext: StreamLanguage.define(properties), label: 'Properties' }
      return null
  }
}

// Syntax colours drawn from the console palette; muted, not neon.
const highlight = HighlightStyle.define([
  { tag: [t.keyword, t.operatorKeyword, t.modifier], color: 'var(--cm-keyword)' },
  { tag: [t.string, t.special(t.string), t.regexp], color: 'var(--cm-string)' },
  { tag: [t.number, t.bool, t.null, t.atom], color: 'var(--cm-number)' },
  { tag: [t.comment, t.lineComment, t.blockComment], color: 'var(--subtle)', fontStyle: 'italic' },
  { tag: [t.propertyName, t.attributeName, t.definition(t.propertyName)], color: 'var(--cm-prop)' },
  { tag: [t.typeName, t.className, t.tagName], color: 'var(--cm-type)' },
  { tag: [t.function(t.variableName), t.function(t.propertyName)], color: 'var(--cm-fn)' },
  { tag: [t.heading], fontWeight: '650' },
  { tag: [t.link, t.url], textDecoration: 'underline' },
  { tag: [t.meta, t.processingInstruction], color: 'var(--muted)' },
])

const baseTheme = (dark: boolean) =>
  EditorView.theme(
    {
      '&': { height: '100%', backgroundColor: 'transparent', color: 'var(--text)', fontSize: '13px' },
      '.cm-scroller': { fontFamily: 'var(--font-mono)', lineHeight: '1.6' },
      '.cm-content': { caretColor: 'var(--accent)', padding: '12px 0' },
      '.cm-cursor': { borderLeftColor: 'var(--accent)', borderLeftWidth: '2px' },
      '.cm-gutters': { backgroundColor: 'transparent', color: 'var(--subtle)', border: 'none', paddingLeft: '8px' },
      '.cm-activeLine': { backgroundColor: 'var(--hover)' },
      '.cm-activeLineGutter': { backgroundColor: 'transparent', color: 'var(--text)' },
      '&.cm-focused': { outline: 'none' },
      '&.cm-focused .cm-selectionBackground, .cm-selectionBackground, ::selection': { backgroundColor: 'var(--accent-ring) !important' },
      '.cm-panels': { backgroundColor: 'var(--surface)', color: 'var(--text)', borderColor: 'var(--hairline)' },
      '.cm-searchMatch': { backgroundColor: 'var(--warning-soft)', outline: '1px solid var(--warning)' },
      '.cm-tooltip': { backgroundColor: 'var(--overlay-bg)', border: '1px solid var(--hairline)', borderRadius: '8px' },
      '.cm-foldPlaceholder': { backgroundColor: 'var(--inset)', border: 'none', color: 'var(--muted)' },
      '.cm-matchingBracket': { backgroundColor: 'var(--accent-soft)', outline: 'none' },
    },
    { dark },
  )

export default function FileEditor({
  pod,
  entry,
  readOnly,
  onClose,
  onSaved,
}: {
  pod: Pod
  entry: FileEntry
  readOnly?: boolean
  onClose: () => void
  onSaved?: () => void
}) {
  const host = useRef<HTMLDivElement>(null)
  const view = useRef<EditorView | null>(null)
  const themeComp = useRef(new Compartment())
  const saved = useRef('')
  const saveRef = useRef<() => void>(() => {})
  const [state, setState] = useState<'loading' | 'ready' | 'binary' | 'error'>('loading')
  const [error, setError] = useState('')
  const [dirty, setDirty] = useState(false)
  const [saving, setSaving] = useState(false)
  const theme = useResolvedTheme()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const lang = languageFor(entry.name)
  const url = `${API_BASE}${podPath(pod.name)}/files/content?path=${encodeURIComponent(entry.path)}`

  useEffect(() => {
    const ac = new AbortController()
    ;(async () => {
      try {
        const res = await fetch(url, { credentials: 'same-origin', signal: ac.signal })
        if (!res.ok) {
          let msg = res.statusText
          try {
            msg = (await res.json())?.error?.message ?? msg
          } catch {
            /* not JSON */
          }
          throw new ApiError(res.status, 'load', msg)
        }
        const buf = new Uint8Array(await res.arrayBuffer())
        if (buf.subarray(0, 8000).includes(0)) {
          setState('binary')
          return
        }
        const text = new TextDecoder().decode(buf)
        saved.current = text
        setState('ready')
        requestAnimationFrame(() => {
          if (!host.current) return
          view.current = new EditorView({
            parent: host.current,
            state: EditorState.create({
              doc: text,
              extensions: [
                basicSetup,
                keymap.of([
                  {
                    key: 'Mod-s',
                    preventDefault: true,
                    run: () => {
                      saveRef.current()
                      return true
                    },
                  },
                ]),
                lang?.ext ?? [],
                syntaxHighlighting(highlight),
                themeComp.current.of(baseTheme(document.documentElement.getAttribute('data-theme') === 'dark')),
                EditorState.readOnly.of(!!readOnly),
                EditorView.updateListener.of((u) => {
                  if (u.docChanged) setDirty(u.state.doc.toString() !== saved.current)
                }),
              ],
            }),
          })
          view.current.focus()
        })
      } catch (e) {
        if ((e as Error).name === 'AbortError') return
        setError(errorMessage(e))
        setState('error')
      }
    })()
    return () => {
      ac.abort()
      view.current?.destroy()
      view.current = null
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [url])

  useEffect(() => {
    view.current?.dispatch({ effects: themeComp.current.reconfigure(baseTheme(theme === 'dark')) })
  }, [theme, state])

  const save = async () => {
    const v = view.current
    if (!v || readOnly || saving) return
    const text = v.state.doc.toString()
    setSaving(true)
    try {
      const res = await fetch(url, {
        method: 'PUT',
        credentials: 'same-origin',
        headers: { 'X-Cloudify': '1', 'Content-Type': 'application/octet-stream' },
        body: text,
      })
      if (!res.ok) {
        let msg = `Save failed (${res.status})`
        try {
          msg = (await res.json())?.error?.message ?? msg
        } catch {
          /* not JSON */
        }
        throw new Error(msg)
      }
      saved.current = text
      setDirty(v.state.doc.toString() !== text)
      toast.success('Saved', entry.name)
      onSaved?.()
    } catch (e) {
      toast.error(e, 'Could not save the file')
    } finally {
      setSaving(false)
    }
  }
  saveRef.current = save

  // Warn before leaving the page with unsaved edits.
  useEffect(() => {
    if (!dirty) return
    const h = (e: BeforeUnloadEvent) => e.preventDefault()
    window.addEventListener('beforeunload', h)
    return () => window.removeEventListener('beforeunload', h)
  }, [dirty])

  const close = () => {
    if (!dirty) return onClose()
    confirm({
      title: 'Discard your changes?',
      description: `${entry.name} has edits that aren’t saved.`,
      confirmLabel: 'Discard changes',
      onConfirm: onClose,
    })
  }

  return (
    <div className="tool editor">
      <div className="tool__bar">
        <Button size="sm" variant="ghost" icon={IconBack} onClick={close}>
          Files
        </Button>
        <div className="editor__title">
          <span className="mono truncate" title={entry.path}>
            {entry.path}
          </span>
          <span className="editor__meta">
            {lang?.label ?? 'Plain text'}, {formatBytes(entry.size)}
            {readOnly ? ', read only' : dirty ? ', unsaved changes' : ''}
          </span>
        </div>
        <div className="grow" />
        <a className="btn btn--ghost btn--sm btn--icon" href={`${url}&download=1`} aria-label="Download" title="Download">
          <IconDownload size={16} />
        </a>
        {!readOnly && state === 'ready' && (
          <Button size="sm" variant={dirty ? 'primary' : 'secondary'} icon={IconSave} loading={saving} disabled={!dirty} onClick={save} title="Save (Ctrl+S)">
            Save
          </Button>
        )}
      </div>
      <div className="tool__body editor__body">
        {state === 'loading' && (
          <div style={{ padding: 24 }}>
            <SkeletonText lines={8} />
          </div>
        )}
        {state === 'binary' && (
          <EmptyState compact icon={IconWarning} title="This looks like a binary file" description="It can’t be edited as text. Download it instead." />
        )}
        {state === 'error' && <EmptyState compact icon={IconWarning} title="Could not open the file" description={error} />}
        <div ref={host} className="editor__cm" hidden={state !== 'ready'} />
      </div>
      {confirmNode}
    </div>
  )
}
