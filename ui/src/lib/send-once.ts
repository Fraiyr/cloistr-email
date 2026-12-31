import { isAxiosError } from 'axios'
import { emailAPI, type SendEmailRequest, type SendEmailResponse } from './api'
import { DRAFT_KEY_PREFIX, draftsOwner } from './draft-autosave'

/** Nobody can say yet whether the message went out. */
export class SendUncertainError extends Error {
  /** nobodyKnows: the server itself cannot say, so asking it again is no use. */
  constructor(readonly nobodyKnows = false) {
    super('We could not confirm whether your message was sent. Look in Sent before you send it again.')
    this.name = 'SendUncertainError'
  }
}

/** The server is still at it: not failed, and not in Sent yet either. */
export class StillSendingError extends Error {
  constructor(message = 'Your message is still being sent. This can take a few minutes. Press Send again later to see whether it went out; it will not be sent twice.') {
    super(message)
    this.name = 'StillSendingError'
  }
}

/** One message being sent: its id, and what it said when it was last tried. */
export interface SendAttempt {
  id: string
  content: string
  /** The last try had no answer. */
  open: boolean
}

const slot = (draftKey: string) => `${DRAFT_KEY_PREFIX}send:${draftKey}@${draftsOwner() ?? ''}`

/** The attempt survives a reload of the tab, like the message it belongs to. */
export function loadAttempt(draftKey: string): SendAttempt | null {
  try {
    return JSON.parse(sessionStorage.getItem(slot(draftKey)) ?? 'null') as SendAttempt | null
  } catch {
    return null
  }
}
function saveAttempt(draftKey: string, attempt: SendAttempt | null): void {
  try {
    if (attempt) sessionStorage.setItem(slot(draftKey), JSON.stringify(attempt))
    else sessionStorage.removeItem(slot(draftKey))
  } catch {
    // Unavailable: the id lives as long as the page.
  }
}

/** A digest, so that no text of the message is stored with the attempt. */
export async function contentDigest(fields: unknown): Promise<string> {
  const hash = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(JSON.stringify(fields)))
  return Array.from(new Uint8Array(hash), (b) => b.toString(16).padStart(2, '0')).join('')
}

const pause = (ms: number) => new Promise((r) => setTimeout(r, ms))

/** What became of a send without an answer. Null: it did not go out. */
async function outcome(id: string, everyMs: number, tries: number): Promise<SendEmailResponse | null> {
  let none = 0
  let pending = false
  for (let i = 0; i < tries; i++) {
    await pause(everyMs)
    try {
      const { data } = await emailAPI.sendState(id)
      if (data.state === 'unknown') throw new SendUncertainError(true)
      pending = data.state === 'pending'
      if (data.state === 'sent' && data.result) return data.result
      // The request itself may still be on its way: believe the second one.
      if (data.state === 'none' && ++none > 1) return null
    } catch (err) {
      if (!isAxiosError(err)) throw err // somebody else signed in
    }
  }
  if (pending) throw new StillSendingError()
  throw new SendUncertainError()
}

/**
 * As outcome(). When the server says that nobody can know, the attempt is over:
 * the user is told to look in Sent, and the next press is a message of its own.
 * Otherwise a send that never ends would stand in the way of every later one.
 * While it is still running, or the server was not reached, the attempt stays: a
 * new id could send the message twice. The server calls no send running for more
 * than six minutes, so this ends.
 */
async function settle(draftKey: string, id: string, everyMs: number, tries: number): Promise<SendEmailResponse | null> {
  try {
    return await outcome(id, everyMs, tries)
  } catch (err) {
    if (err instanceof SendUncertainError && err.nobodyKnows) saveAttempt(draftKey, null)
    throw err
  }
}

/** The server itself refused, so nothing went out. nginx answers without a code. */
function refused(err: unknown): boolean {
  if (!isAxiosError(err)) return true
  const code = (err.response?.data as { code?: unknown } | undefined)?.code
  return typeof code === 'string' && code !== 'SEND_IN_PROGRESS'
}

/**
 * Sends a message once, however often this is called for the same draft. When
 * no answer arrives it asks what became of the message instead of guessing.
 */
export async function sendOnce(
  draftKey: string,
  content: string,
  build: () => Promise<SendEmailRequest>,
  { everyMs = 3000, tries = 40 } = {},
): Promise<SendEmailResponse> {
  let attempt = loadAttempt(draftKey)
  if (attempt?.open && attempt.content !== content) {
    // Changed since a try nobody answered. The server knows only the id, and
    // would answer for the earlier text.
    const earlier = await settle(draftKey, attempt.id, everyMs, tries).catch((err: unknown) => {
      if (!(err instanceof StillSendingError)) throw err
      throw new StillSendingError('An earlier version of this message is still being sent, so this one was not. Press Send again in a few minutes.')
    })
    saveAttempt(draftKey, null)
    if (earlier) {
      throw new Error('An earlier version of this message was already sent; it is in Sent. Press Send again to send this version too.')
    }
    attempt = null
  }
  const id = attempt?.id ?? crypto.randomUUID()
  const request = { ...(await build()), send_id: id }
  saveAttempt(draftKey, { id, content, open: true })
  let result: SendEmailResponse | null
  try {
    result = (await emailAPI.send(request)).data
  } catch (err) {
    if (refused(err)) {
      saveAttempt(draftKey, { id, content, open: false })
      throw err
    }
    result = await settle(draftKey, id, everyMs, tries)
  }
  if (!result || result.status !== 'sent') {
    saveAttempt(draftKey, { id, content, open: false })
    throw new Error(result?.error || 'Your message was not sent. Please try again.')
  }
  saveAttempt(draftKey, null)
  return result
}
