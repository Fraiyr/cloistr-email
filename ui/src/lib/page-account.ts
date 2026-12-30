/**
 * The account this page belongs to.
 *
 * The sign-in lives in localStorage, which every tab shares. When somebody else
 * signs in from another tab, a page that is still open must not go on under
 * their name. So a page belongs to one account from its first render until it is
 * left: once storage names another one, its requests stop and it says so.
 */
import { useSyncExternalStore } from 'react'

const ACCOUNT_KEY = 'user_pubkey'
const TOKEN_KEY = 'access_token'

/** Sent with every request; the server refuses a token of another account. */
export const ACCOUNT_HEADER = 'X-Mail-Account'

export class AccountChangedError extends Error {
  constructor() {
    super('Someone else signed in here')
    this.name = 'AccountChangedError'
  }
}

let account: string | null = null
let lastAccount: string | null = null
let replaced = false
/** The stored token (null: none) the server said is not this page's. */
let refusedToken: string | null | undefined
const watchers = new Set<() => void>()
const leaveHandlers = new Set<() => void>()

/**
 * Ties the page to `pubkey`. `pageToken` is the token the sign-in was confirmed
 * with; when it is the stored one, storage is made to name its owner. Returns
 * true if another account used this page before without a reload, so that what
 * it left in memory can be dropped.
 */
export function adoptAccount(pubkey: string, pageToken?: string | null): boolean {
  if (localStorage.getItem(TOKEN_KEY) && (localStorage.getItem(TOKEN_KEY) === pageToken || !localStorage.getItem(ACCOUNT_KEY))) {
    localStorage.setItem(ACCOUNT_KEY, pubkey)
  }
  const other = lastAccount !== null && lastAccount !== pubkey
  account = lastAccount = pubkey
  replaced = false
  refusedToken = undefined
  check()
  return other
}

/** The signed-in part of the page is gone (signed out). */
export function releaseAccount(): void {
  account = null
  replaced = false
  refusedToken = undefined
}

export const pageAccount = () => account

/** The token to send, or null when signed out. Throws when it is not this page's. */
export function tokenForRequest(): string | null {
  const token = localStorage.getItem(TOKEN_KEY)
  check()
  if (replaced) throw new AccountChangedError()
  return token
}

/** Compares the page with what is stored now, and tells the page. */
function check(): void {
  if (!account) return
  const stored = localStorage.getItem(ACCOUNT_KEY)
  // Signed out elsewhere is not somebody else: requests then answer 401. A
  // token without a name is left to the server, which knows whose it is.
  const token = localStorage.getItem(TOKEN_KEY)
  setReplaced(token === refusedToken || (!!token && !!stored && stored !== account))
}

/** Whether somebody else is signed in right now. */
export function isAccountReplaced(): boolean {
  check()
  return replaced
}

function setReplaced(now: boolean): void {
  if (now === replaced) return
  replaced = now
  if (now) leaveHandlers.forEach((f) => f())
  watchers.forEach((f) => f())
}

/** The server said the token belongs to another account. */
export function accountRefused(): void {
  if (!account) return
  refusedToken = localStorage.getItem(TOKEN_KEY)
  setReplaced(true)
}

/** Runs `save` when the page stops being the signed-in account's. */
export function onLeaveAccount(save: () => void): () => void {
  leaveHandlers.add(save)
  return () => leaveHandlers.delete(save)
}

/** Saves unsent text now: this page is about to become another account's. */
export function leaveAccount(): void {
  leaveHandlers.forEach((f) => f())
}

function subscribe(f: () => void): () => void {
  watchers.add(f)
  window.addEventListener('storage', check)
  window.addEventListener('focus', check)
  document.addEventListener('visibilitychange', check)
  return () => {
    watchers.delete(f)
    window.removeEventListener('storage', check)
    window.removeEventListener('focus', check)
    document.removeEventListener('visibilitychange', check)
  }
}

/** Who is signed in now, as far as storage says. */
export const signedInAccount = () => localStorage.getItem(ACCOUNT_KEY)

/** True while another account is signed in than the page's own. */
export function useAccountReplaced(): boolean {
  return useSyncExternalStore(subscribe, () => replaced)
}
