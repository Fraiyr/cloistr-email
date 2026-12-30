/**
 * draft-autosave.ts
 *
 * Pure localStorage utilities for compose-screen draft autosave.
 * Every function wraps storage access in try/catch so quota errors and
 * private-browsing restrictions are silently ignored rather than thrown.
 */

import type { EncryptionMode } from './nostr'

export interface ComposeDraft {
  to: string
  cc: string
  subject: string
  body: string
  encryptionMode: EncryptionMode
  showCc: boolean
  savedAt: number
}

/**
 * Versioned wrapper stored in localStorage.
 * Bump DRAFT_VERSION if the shape changes in a breaking way.
 */
const DRAFT_VERSION = 1

interface StoredDraft {
  v: number
  draft: ComposeDraft
}

/**
 * Returns the localStorage key for the current compose context.
 * Fresh compose, reply, and forward each get their own slot so they never
 * clobber each other.
 */
export function composeDraftKey(context: {
  replyId?: string | null
  forwardId?: string | null
}): string {
  if (context.replyId) return `email_draft_reply_${context.replyId}`
  if (context.forwardId) return `email_draft_forward_${context.forwardId}`
  return 'email_draft_compose'
}

/**
 * Serializes `draft` to localStorage under `key`.
 * Fails silently on storage errors.
 */
/** Prefix of every key this module writes. */
export const DRAFT_KEY_PREFIX = 'email_draft_'
/** The stores this module uses, skipping any the environment lacks. */
function stores(): Storage[] {
  const out: Storage[] = []
  try {
    if (typeof localStorage !== 'undefined') out.push(localStorage)
  } catch {
    // access denied
  }
  try {
    if (typeof sessionStorage !== 'undefined') out.push(sessionStorage)
  } catch {
    // access denied
  }
  return out
}
function store(name: 'local' | 'session'): Storage | undefined {
  try {
    if (name === 'local') return typeof localStorage !== 'undefined' ? localStorage : undefined
    return typeof sessionStorage !== 'undefined' ? sessionStorage : undefined
  } catch {
    return undefined
  }
}

/**
 * The account that has claimed the drafts in this page load (see
 * claimDrafts). Until one has, nothing is restored or saved, so a page that
 * mounts before the account is known cannot show another account's draft.
 */
let currentOwner: string | null = null

/** Records, in EACH store, which account its drafts belong to. */
const OWNER_KEY = DRAFT_KEY_PREFIX + 'owner'

/**
 * Saves `draft` under `key`. A sensitive draft (encrypted, or a reply to or
 * forward of encrypted mail, so it can hold a decrypted subject or quoted
 * text) goes to sessionStorage: it survives a reload but not closing the tab,
 * and is never written to disk in clear. Others go to localStorage.
 */
export function saveDraft(key: string, draft: ComposeDraft, opts?: { sensitive?: boolean }): void {
  const stored: StoredDraft = { v: DRAFT_VERSION, draft }
  if (currentOwner === null) return
  const [keep, other] = opts?.sensitive ? [store('session'), store('local')] : [store('local'), store('session')]
  try {
    keep?.setItem(OWNER_KEY, currentOwner)
    keep?.setItem(key, JSON.stringify(stored))
  } catch {
    // Storage full or unavailable: the draft lives only in memory.
  }
  try {
    other?.removeItem(key)
  } catch {
    // ignore
  }
}

/**
 * Loads and validates a draft from localStorage.
 * Returns null if the slot is empty, the data is malformed, or the version
 * does not match.
 */
export function loadDraft(key: string): ComposeDraft | null {
  try {
    if (currentOwner === null) return null
    let raw: string | null = null
    for (const st of [store('session'), store('local')]) {
      if (!st || st.getItem(OWNER_KEY) !== currentOwner) continue
      raw = st.getItem(key)
      if (raw) break
    }
    if (!raw) return null

    const parsed = JSON.parse(raw) as StoredDraft
    if (parsed.v !== DRAFT_VERSION) return null

    const d = parsed.draft
    if (
      typeof d.to !== 'string' ||
      typeof d.cc !== 'string' ||
      typeof d.subject !== 'string' ||
      typeof d.body !== 'string' ||
      typeof d.savedAt !== 'number'
    ) {
      return null
    }
    return d
  } catch {
    return null
  }
}

/**
 * Removes the draft from localStorage.
 * Call this after a successful send.
 */
export function clearDraft(key: string): void {
  for (const st of stores()) {
    try {
      st.removeItem(key)
    } catch {
      // ignore
    }
  }
}

/** Removes every saved draft, in both stores. Used on sign-out. */
export function clearAllDrafts(): void {
  currentOwner = null
  for (const st of stores()) clearStore(st)
}

/** Removes this module's keys from one store. */
function clearStore(st: Storage): void {
  try {
    const keys: string[] = []
    for (let i = 0; i < st.length; i++) {
      const k = st.key(i)
      if (k && k.startsWith(DRAFT_KEY_PREFIX)) keys.push(k)
    }
    keys.forEach((k) => st.removeItem(k))
  } catch {
    // ignore
  }
}

/**
 * Called with the signed-in account: if the saved drafts belong to another
 * account, they are removed before this one can see them.
 */
export function claimDrafts(pubkey: string): void {
  // Each store is checked on its own: a sign-out in one tab clears only that
  // tab's session store, so another tab's store can still hold the previous
  // account's drafts, stamped with that account.
  for (const st of stores()) {
    try {
      // No owner: drafts saved before owners were recorded, account unknown.
      if (st.getItem(OWNER_KEY) !== pubkey) clearStore(st)
      st.setItem(OWNER_KEY, pubkey)
    } catch {
      // ignore
    }
  }
  currentOwner = pubkey
}

/**
 * Returns true if the draft has at least one non-empty, meaningful field.
 * Used to avoid saving or restoring empty drafts.
 */
export function hasDraftContent(draft: ComposeDraft): boolean {
  return !!(draft.to.trim() || draft.subject.trim() || draft.body.trim())
}
