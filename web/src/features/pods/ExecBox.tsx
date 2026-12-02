import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { Button, Disclosure, Input } from '../../components'
import { IconPlay } from '../../icons'
import { api, errorMessage } from '../../lib/api'
import { podPath } from '../../lib/pods'
import type { ExecResult, Pod } from '../../lib/workloads'

/** One-off command runner (POST /exec) for quick checks without a session. */
export function ExecBox({ pod }: { pod: Pod }) {
  const [cmd, setCmd] = useState('')
  const exec = useMutation({
    mutationFn: (shell: string) => api<ExecResult>(`${podPath(pod.name)}/exec`, { method: 'POST', body: { shell, timeoutSeconds: 60 } }),
  })
  const r = exec.data
  return (
    <div className="panel panel--pad">
      <Disclosure summary="Run a single command" hint="Output is captured and shown below; good for quick checks.">
        <form
          className="exec"
          onSubmit={(e) => {
            e.preventDefault()
            if (cmd.trim()) exec.mutate(cmd.trim())
          }}
        >
          <Input mono value={cmd} onChange={(e) => setCmd(e.target.value)} placeholder="ls -la /data" aria-label="Command" autoComplete="off" spellCheck={false} />
          <Button type="submit" icon={IconPlay} loading={exec.isPending} disabled={!cmd.trim()}>
            Run
          </Button>
        </form>
        {exec.isError && <p className="field__error" style={{ marginTop: 10 }}>{errorMessage(exec.error)}</p>}
        {r && (
          <div className="exec__out">
            <div className="exec__meta">
              <span className={r.exitCode === 0 ? 'ok' : 'bad'}>Exit code {r.exitCode}</span>
              <span>{r.duration}</span>
              {r.timedOut && <span className="bad">Timed out</span>}
              {r.truncated && <span>Output truncated</span>}
            </div>
            {r.stdout && <pre className="code-block">{r.stdout}</pre>}
            {r.stderr && <pre className="code-block code-block--err">{r.stderr}</pre>}
            {!r.stdout && !r.stderr && <p className="muted">No output.</p>}
          </div>
        )}
      </Disclosure>
    </div>
  )
}
