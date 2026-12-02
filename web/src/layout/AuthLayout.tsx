import type { ReactNode } from 'react'
import { LogoMark } from '../components'

/** Centered single-column layout for sign-in, enrolment, invites and device approval. */
export function AuthLayout({ children, wide, aside }: { children: ReactNode; wide?: boolean; aside?: ReactNode }) {
  return (
    <div className="auth">
      <header className="auth__top">
        <span className="logo">
          <LogoMark size={22} />
          <span className="logo__word">Cloudify</span>
        </span>
        {aside}
      </header>
      <main className={wide ? 'auth__main auth__main--wide' : 'auth__main'}>{children}</main>
    </div>
  )
}

export function AuthHeading({ title, description }: { title: ReactNode; description?: ReactNode }) {
  return (
    <div className="auth__heading">
      <h1>{title}</h1>
      {description && <p>{description}</p>}
    </div>
  )
}
