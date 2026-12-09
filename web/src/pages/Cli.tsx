import { useState } from 'react'
import { Link } from 'react-router'
import { CopyField, PageHeader, Panel, Segmented } from '../components'

type Platform = 'unix' | 'windows'

/** Install and sign-in instructions for the CLI, pre-filled for this console. */
export function Cli() {
  const origin = window.location.origin
  const [platform, setPlatform] = useState<Platform>(() =>
    /windows/i.test(navigator.userAgent) ? 'windows' : 'unix',
  )
  const install = platform === 'windows' ? `irm ${origin}/cli.ps1 | iex` : `curl -fsSL ${origin}/cli.sh | sh`

  return (
    <div className="stack" style={{ '--gap': '24px' } as React.CSSProperties}>
      <PageHeader
        title="CLI"
        description="Run everything you can do here from a terminal or a script. The CLI uses your own account and permissions."
      />

      <Panel title="Set up in two steps">
        <ol className="steps">
          <li>
            <div className="row row--between" style={{ marginBottom: 8 }}>
              <div className="steps__title">Install</div>
              <Segmented
                label="Operating system"
                value={platform}
                onChange={setPlatform}
                options={[
                  { key: 'unix', label: 'macOS / Linux' },
                  { key: 'windows', label: 'Windows' },
                ]}
              />
            </div>
            <CopyField value={install} wrap />
            <p className="muted" style={{ marginTop: 8 }}>
              {platform === 'windows'
                ? 'Run in PowerShell. Installs cloudify.exe for your user and adds it to your PATH.'
                : 'Installs to /usr/local/bin, or ~/.local/bin if that is not writable. No sudo needed.'}
            </p>
          </li>
          <li>
            <div className="steps__title">Sign in</div>
            <CopyField value={`cloudify login ${origin}`} wrap />
            <p className="muted" style={{ marginTop: 8 }}>
              Opens this console in your browser to approve the sign-in. No password is typed into the terminal.
            </p>
          </li>
        </ol>
      </Panel>

      <Panel title="Try it">
        <div className="stack" style={{ '--gap': '10px' } as React.CSSProperties}>
          <Example cmd="cloudify pods ls" text="List your pods" />
          <Example cmd="cloudify nodes ls" text="Servers, and how they reach each other" />
          <Example cmd="cloudify ssh <pod>" text="Open a shell in a pod" />
          <Example cmd="cloudify forward <pod> <port>" text="Use a pod port on this computer, privately" />
          <Example cmd="cloudify endpoints check <host>" text="Test an endpoint like a visitor would" />
          <Example cmd="cloudify system check" text="Look for Cloudify updates" />
          <Example cmd="cloudify --help" text="Every command" />
        </div>
      </Panel>

      <Panel title="Scripts, CI and AI agents">
        <div className="stack" style={{ '--gap': '10px' } as React.CSSProperties}>
          <p className="muted">
            Add <code>--json</code> to any command for machine-readable output. For CI or an AI agent, create an{' '}
            <Link to="/account?tab=tokens">access token</Link> with only the permissions it needs and sign in with it:
          </p>
          <CopyField value={`cloudify login ${origin} --token <token>`} wrap />
          <p className="muted">
            <code>cloudify agent-guide</code> prints an operating guide written for AI agents that drive the CLI.
          </p>
          <p className="muted">
            AI assistants that speak MCP (Claude, Cursor, and others) can use every command as a tool, with your permissions.{' '}
            <code>--read-only</code> offers only commands that look at things.
          </p>
          <CopyField value="claude mcp add cloudify -- cloudify mcp" wrap />
        </div>
      </Panel>
    </div>
  )
}

function Example({ cmd, text }: { cmd: string; text: string }) {
  return (
    <div className="cli-example">
      <CopyField value={cmd} />
      <span className="muted">{text}</span>
    </div>
  )
}
