/**
 * What somebody set up in Mail that is kept in this browser: the signature and
 * the filter rules. Each account has its own, because people share browsers and
 * a signature goes out with the mail.
 */
import { pageAccount } from './page-account'

export const SIGNATURE = 'email_signature'
export const FILTER_RULES = 'cloistr-email-filter-rules'
export const ENCRYPT_NOTICE_SEEN = 'email_encrypt_notice'

const slot = (name: string, pubkey: string) => `${name}@${pubkey}`

/**
 * These used to be stored once per browser. The first account to open Mail
 * after that takes them over; nobody else ever sees them. Whose they were is
 * not recorded, so on a shared browser this can be the wrong person.
 */
export function claimPrefs(pubkey: string): void {
  for (const name of [SIGNATURE, FILTER_RULES]) {
    try {
      const shared = localStorage.getItem(name)
      if (shared === null) continue
      if (localStorage.getItem(slot(name, pubkey)) === null) localStorage.setItem(slot(name, pubkey), shared)
      localStorage.removeItem(name)
    } catch {
      // Storage full or blocked: the shared value stays and is tried again.
    }
  }
}

/** The page's account's own value; null when unset or nobody is signed in. */
export function readPref(name: string): string | null {
  const account = pageAccount()
  try {
    return account && localStorage.getItem(slot(name, account))
  } catch {
    return null
  }
}

/** Throws when it cannot be stored, so that nobody is told it was. */
export function writePref(name: string, value: string): void {
  const account = pageAccount()
  if (!account) throw new Error('not signed in')
  localStorage.setItem(slot(name, account), value)
}

export const readSignature = () => readPref(SIGNATURE) ?? ''
