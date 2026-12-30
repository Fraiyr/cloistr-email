import { useNostrAuth } from '@cloistr/auth'
import { nip19 } from 'nostr-tools'
import { pageAccount, signedInAccount } from '../lib/page-account'

/** Shown instead of the page when another account signed in from another tab. */
export default function AccountReplaced() {
  const keys = useNostrAuth().authState?.keys ?? []
  const own = pageAccount()
  const now = signedInAccount()
  const name = (pubkey: string) => {
    const label = keys.find((k) => k.pubkey === pubkey)?.name
    try {
      return label || nip19.npubEncode(pubkey).slice(0, 12) + '…'
    } catch {
      return pubkey.slice(0, 12) + '…'
    }
  }
  // Both among the signer's keys: one person who changed identity.
  const samePerson = !!own && !!now && [own, now].every((p) => keys.some((k) => k.pubkey === p))
  return (
    // Over everything, open dialogs and menus included.
    <div
      role="alertdialog"
      aria-modal="true"
      aria-labelledby="account-replaced"
      className="fixed inset-0 overflow-auto flex items-center justify-center p-4 bg-cloistr-bg"
      style={{ zIndex: 2147483647 }}
    >
      <div className="max-w-md w-full bg-cloistr-bg-elevated border border-cloistr-border rounded-lg p-6">
        <h1 id="account-replaced" className="text-xl font-bold mb-2 text-cloistr-text">
          {samePerson ? 'You changed identity' : 'Someone else signed in here'}
        </h1>
        <p className="text-sm text-cloistr-text mb-2 break-words">
          {samePerson
            ? `This page is for ${name(own)}; you are now using ${name(now)}. Nothing more is sent from it.`
            : 'This page belonged to another account, so it has stopped and nothing more is sent from it.'}
        </p>
        <p className="text-sm text-cloistr-text mb-4">
          If you were writing a message, sign in again with that account in another tab and come back here: it is still there.
          Continuing with the account that is signed in now closes it. A message without encryption is kept on this device for your next sign-in.
        </p>
        <button
          type="button"
          autoFocus
          onClick={() => window.location.replace('/inbox')}
          className="min-h-[44px] px-4 py-2 bg-cloistr-primary text-white rounded-lg hover:bg-cloistr-primary-hover transition text-sm"
        >
          Continue with the account signed in now
        </button>
      </div>
    </div>
  )
}
