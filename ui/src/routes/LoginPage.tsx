/**
 * LoginPage — purpose landing + login CTA for mail.cloistr.xyz
 *
 * Unauthenticated users land here. Rather than an opaque login wall, we show a
 * short purpose-conveying hero (normie adoption: a cold visitor should
 * understand what the page is). Signer-session users never reach this page —
 * BackendAuthProvider's SSO probe auto-authenticates them first.
 *
 * SIGN-IN LIVES IN THE HEADER. This page used to carry its own "Sign in with
 * Cloistr" button in the body, because the Header suppresses its Sign In button
 * for backend-auth apps that pass no `onSignIn`. The result was a sign-in
 * affordance that sat somewhere different in mail than in every other Cloistr
 * app. Passing `onSignIn` re-enables the standard one; do not add a second.
 *
 * Auth bridge: when LoginModal completes, @cloistr/auth's signer is set;
 * handleClose hands it to loginWithSigner (email backend challenge/verify → JWT
 * → navigates to the intended route, defaulting to /inbox).
 *
 * Error state: the App.tsx loop breaker navigates here with
 * location.state.authError when it detects rapid oscillation between /login and
 * a protected route. This surfaces a human-readable message instead of leaving
 * the user watching an infinite flicker.
 */

import { useEffect, useState } from 'react'
import { useLocation } from 'react-router-dom'
import { useNostrAuth } from '@cloistr/auth'
import { Header, LoginModal } from '@cloistr/ui/components'
import { useLoginWithSigner } from '../hooks/useLoginWithSigner'
import { SIGNER_URL, SIGNER_HOST } from '../lib/serviceConfig'
import { serverSessionEnded } from '../lib/api'

export const FEATURES = [
  { icon: '🔑', title: 'Your keys, your inbox', body: 'Your Nostr key is your identity. Sign in with a username and password, or with your own signer.' },
  { icon: '🔒', title: 'Encryption when you want it', body: 'Messages start as ordinary email. When you write to someone with a Nostr identity, you can choose to end-to-end encrypt the message in Compose.' },
  { icon: '✉️', title: 'Real email, too', body: 'Send and receive with the rest of the world over SMTP. One address for Nostr, email, and Lightning.' },
]

export default function LoginPage() {
  const { signer } = useNostrAuth()
  const { loginWithSigner } = useLoginWithSigner()
  const [modalOpen, setModalOpen] = useState(false)
  const [loginError, setLoginError] = useState<string | null>(null)

  // The App.tsx loop breaker passes an authError in location state when it
  // detects repeated /login ↔ protected-route oscillation. Show it here so the
  // user knows something went wrong and can take action (sign in manually).
  const location = useLocation()
  const notice = (location.state as { notice?: string } | null)?.notice ?? null
  const locationError = (location.state as { authError?: string } | null)?.authError ?? null

  const [sessionLeft, setSessionLeft] = useState(false)
  useEffect(() => {
    let here = true
    void serverSessionEnded().then((ended) => here && setSessionLeft(!ended))
    return () => {
      here = false
    }
  }, [])

  const handleClose = async () => {
    setModalOpen(false)
    setLoginError(null)
    if (signer) {
      try {
        await loginWithSigner(signer)
        // loginWithSigner navigates on success
      } catch (err) {
        const msg = err instanceof Error ? err.message : 'Sign-in failed'
        setLoginError(msg)
        console.error('LoginPage: loginWithSigner failed', err)
      }
    }
  }

  // Prefer a fresh login-attempt error over the stale loop-breaker message.
  const displayError = loginError ?? locationError

  return (
    <>
      {/* Sign-in lives in the header, and ONLY in the header.
          Passing onSignIn is what makes the header render its Sign In button:
          for backend-auth apps the Header suppresses it when the handler is
          absent (`externalAuth && !auth?.onSignIn`), which is why this page
          previously showed no header button and grew a bespoke one in the body
          instead — the exact inconsistency across apps we are removing. */}
      <Header
        activeServiceId="email"
        auth={{ authenticated: false, onSignIn: () => setModalOpen(true) }}
        signerUrl={SIGNER_URL}
      />
    <div className="flex flex-col items-center justify-center px-6 py-12 text-center" style={{minHeight:"100dvh"}}>
      <div className="max-w-2xl">
        <h1 className="text-4xl font-bold mb-3">Cloistr Mail</h1>
        <p className="text-xl text-[var(--cloistr-text-muted)] mb-8">
          Nostr-native email, with end-to-end encryption when you choose it. One address for email, Nostr, and Lightning.
        </p>

        {notice && (
          <p role="status" className="mb-6 rounded-lg border border-[var(--cloistr-border)] px-4 py-3 text-sm">
            {notice}
          </p>
        )}
        {sessionLeft && (
          <p role="status" className="mb-6 rounded-lg border border-[var(--cloistr-border)] px-4 py-3 text-sm">
            You are signed out in this browser, but our server did not confirm it. The session there ends by itself within 24 hours.
          </p>
        )}
        {displayError && (
          <div className="mb-6 rounded-lg border border-[var(--cloistr-error,#f87171)]/40 bg-[var(--cloistr-error,#f87171)]/10 px-4 py-3 text-sm text-[var(--cloistr-error,#dc2626)]">
            {displayError}
          </div>
        )}

        {/* No sign-in button here by design — see the Header above. This stays:
            it is onboarding for someone with no identity yet, not a second way
            to sign in. */}
        <p className="text-sm text-[var(--cloistr-text-muted)]">
          New here? Get a Nostr identity at{' '}
          <a href={SIGNER_URL} className="text-[var(--cloistr-primary-text)] hover:underline">
            {SIGNER_HOST}
          </a>
        </p>

        <div className="mt-12 grid gap-6 sm:grid-cols-3 text-left">
          {FEATURES.map((f) => (
            <div key={f.title} className="rounded-lg border border-[var(--cloistr-border)] p-4">
              <div className="text-2xl mb-2">{f.icon}</div>
              <div className="font-semibold mb-1">{f.title}</div>
              <div className="text-sm text-[var(--cloistr-text-muted)]">{f.body}</div>
            </div>
          ))}
        </div>
      </div>

      <LoginModal isOpen={modalOpen} onClose={handleClose} signerUrl={SIGNER_URL} />
    </div>
    </>
  )
}
