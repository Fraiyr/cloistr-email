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
  /** Saved before the account's setting was known: encryptionMode is nobody's choice. */
  modeOpen?: boolean
  showCc: boolean
  savedAt: number
  /** The server's copy, once there is one. With every field empty it stands for the whole draft. */
  serverId?: string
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

/** Whose drafts this page saves right now. */
export const draftsOwner = () => currentOwner

/** Drafts are stored per account: another account's stay out of reach. */
const slot = (key: string, owner: string) => `${key}@${owner}`

/** Before drafts were stored per account, this named the one they belonged to. */
const OLD_OWNER_KEY = DRAFT_KEY_PREFIX + 'owner'

/** How long another account's drafts are kept on this device. */
const OTHERS_KEPT_MS = 7 * 24 * 60 * 60 * 1000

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
    keep?.setItem(slot(key, currentOwner), JSON.stringify(stored))
  } catch {
    // Storage full or unavailable: the draft lives only in memory.
  }
  try {
    other?.removeItem(slot(key, currentOwner))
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
      raw = st?.getItem(slot(key, currentOwner)) ?? null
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
    // Saved by a page from before encryption on our server was taken out.
    if ((d.encryptionMode as string) === 'server') d.encryptionMode = 'client'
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
  if (currentOwner === null) return
  for (const st of stores()) {
    try {
      st.removeItem(slot(key, currentOwner))
    } catch {
      // ignore
    }
  }
}

/** Removes the account's saved drafts, in both stores. Used on sign-out. */
export function clearAllDrafts(): void {
  const owner = currentOwner
  currentOwner = null
  sweep((_st, _key, of) => of === null || of === owner)
}

/** Removes the drafts for which `drop` says so; `of` is null when nobody's. */
function sweep(drop: (st: Storage, key: string, of: string | null) => boolean): void {
  for (const st of stores()) {
    try {
      const keys = Array.from({ length: st.length }, (_, i) => st.key(i)).filter((k): k is string => !!k?.startsWith(DRAFT_KEY_PREFIX))
      for (const k of keys) {
        const at = k.lastIndexOf('@')
        if (drop(st, k, at < 0 ? null : k.slice(at + 1))) st.removeItem(k)
      }
    } catch {
      // ignore
    }
  }
}

/**
 * Called with the signed-in account; its drafts can be restored from then on.
 *
 * Another account's text stays under its own name for a week, so that it is not
 * lost when somebody else signs in on top. That holds for localStorage only:
 * the session store has what must not outlive its account in this tab
 * (decrypted text), so nobody else's is left there.
 */
export function claimDrafts(pubkey: string): void {
  for (const st of stores()) {
    try {
      const owner = st.getItem(OLD_OWNER_KEY)
      if (!owner) continue
      st.removeItem(OLD_OWNER_KEY)
      for (const k of Array.from({ length: st.length }, (_, i) => st.key(i))) {
        if (k?.startsWith(DRAFT_KEY_PREFIX) && !k.includes('@')) st.setItem(slot(k, owner), st.getItem(k) ?? '')
      }
    } catch {
      // ignore
    }
  }
  sweep((st, key, of) => of !== pubkey && (of === null || st === store('session') || tooOld(st.getItem(key))))
  currentOwner = pubkey
}

function tooOld(raw: string | null): boolean {
  try {
    const savedAt = (JSON.parse(raw ?? '') as StoredDraft).draft.savedAt
    return !(Date.now() - savedAt < OTHERS_KEPT_MS)
  } catch {
    return true
  }
}

/**
 * Returns true if the draft has at least one non-empty, meaningful field.
 * Used to avoid saving or restoring empty drafts.
 */
export function hasDraftContent(draft: ComposeDraft): boolean {
  return !!(draft.to.trim() || draft.subject.trim() || draft.body.trim())
}
