// @vitest-environment jsdom
/**
 * Server-side drafts on the compose screen.
 *
 * Drafts used to live only in this browser's localStorage, so a draft started
 * on one device was not in the Drafts folder anywhere else. The page now
 * saves to the server a few seconds after typing stops: the first save creates
 * the draft, later saves update that same draft, opening /compose?draft=<id>
 * resumes it, and a successful send deletes it.
 *
 * Mode safety: compose starts in the user's preferred encryption mode and
 * saves nothing to the server until that preference is known. A draft that
 * was saved as plaintext and then switched to encrypted is overwritten with
 * its sealed form at once, so the server is not left holding the plaintext.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ComposeFields, ServerDraftRequest } from '../lib/server-draft'
import { AxiosError, AxiosHeaders } from 'axios'
import { claimDrafts, loadDraft, saveDraft } from '../lib/draft-autosave'
import { unsentState } from '../lib/unsent'
import { adoptAccount, releaseAccount } from '../lib/page-account'

const created: ServerDraftRequest[] = []
const updated: Array<{ id: string; req: ServerDraftRequest }> = []
const deleted: string[] = []
const fetched: string[] = []
// What the capabilities endpoint answers with; a pending promise models a
// preference that has not loaded yet.
let capabilities: () => Promise<{ data: { preferred_mode: string } }>
// When false, buildServerDraft behaves as if no signer can seal (returns null).
let canSeal = true
let recipientHasKey = false
let saveFails = false
let draftGone = false
let getStatus = 0
let holdGet: Promise<void> | null = null
let holdSave: Promise<void> | null = null

vi.mock('@cloistr/auth', async (orig) => ({
  ...(await orig<typeof import('@cloistr/auth')>()),
  // Able to encrypt, so the encrypted mode can be chosen; sealing is mocked below.
  useNostrAuth: () => ({ signer: { getPublicKey: async () => 'cd'.repeat(32), nip44Encrypt: async () => 'x', nip44Decrypt: async () => 'x' } }),
}))
vi.mock('../lib/server-draft', async (orig) => ({
  ...(await orig<typeof import('../lib/server-draft')>()),
  // The sealing itself is covered in lib/server-draft.test.ts (node env).
  // Encrypted drafts come back as an opaque stand-in for the envelope.
  buildServerDraft: async (f: ComposeFields): Promise<ServerDraftRequest | null> => {
    if (f.encryptionMode === 'none') return { to: f.to, subject: f.subject, body: f.body, encryption_mode: 'none' }
    if (!canSeal) return null
    return { to: f.to, subject: 'Encrypted message', body: 'SEALED', encryption_mode: 'client' }
  },
  openServerDraft: async (): Promise<ComposeFields> => ({
    to: 'resumed@cloistr.xyz', cc: '', subject: 'Resumed subject', body: 'Resumed body', encryptionMode: 'none',
  }),
}))
vi.mock('../lib/api', async (orig) => ({
  ...(await orig<typeof import('../lib/api')>()),
  emailAPI: {
    createDraft: async (req: ServerDraftRequest) => {
      if (saveFails) throw new Error('offline')
      created.push(req)
      if (holdSave) await holdSave
      return { data: { id: 'srv-1', updated_at: '' } }
    },
    updateDraft: async (id: string, req: ServerDraftRequest) => (updated.push({ id, req }), { data: { id, updated_at: '' } }),
    delete: async (id: string) => (deleted.push(id), { data: {} }),
    // Post-send draft cleanup now hard-deletes via DELETE /email/drafts/{id}
    // (ComposePage no longer calls emailAPI.delete for this).
    deleteDraft: async (id: string) => (deleted.push(id), { data: {} }),
    get: async (id: string) => {
      fetched.push(id)
      if (holdGet) await holdGet
      if (getStatus) {
        const config = { headers: new AxiosHeaders() }
        throw new AxiosError(String(getStatus), 'ERR', config, null, { status: getStatus, statusText: '', headers: {}, config, data: {} })
      }
      return { data: draftGone ? null : { id, to: ['resumed@cloistr.xyz'], subject: 'Resumed subject', body: 'Resumed body', is_encrypted: false } }
    },
    send: async () => ({ data: { status: 'sent' } }),
  },
  keyAPI: {
    discover: async (email: string) =>
      recipientHasKey ? { data: { email, found: true, pubkey: 'ab'.repeat(32) } } : { data: { email, found: false } },
  },
  encryptionAPI: { getCapabilities: () => capabilities() },
}))

beforeEach(() => {
  created.length = 0
  updated.length = 0
  deleted.length = 0
  fetched.length = 0
  capabilities = async () => ({ data: { preferred_mode: 'none' } })
  canSeal = true
  recipientHasKey = false
  saveFails = false
  draftGone = false
  getStatus = 0
  holdGet = null
  holdSave = null
  localStorage.clear()
  sessionStorage.clear()
  claimDrafts('me')
})
afterEach(cleanup)

async function renderAt(path: string) {
  const { default: ComposePage } = await import('./ComposePage')
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter initialEntries={[path]}>
        <ComposePage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const WAIT = { timeout: 8000 }

describe('server drafts', () => {
  it('creates the draft once, then updates the same draft', async () => {
    await renderAt('/compose')
    fireEvent.change(screen.getByPlaceholderText('recipient@example.com'), { target: { value: 'bob@cloistr.xyz' } })
    fireEvent.change(screen.getByPlaceholderText('Email subject'), { target: { value: 'Quarterly' } })
    fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: 'first' } })
    await waitFor(() => expect(created).toHaveLength(1), WAIT)
    expect(created[0]).toMatchObject({ to: 'bob@cloistr.xyz', subject: 'Quarterly', body: 'first' })

    fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: 'second' } })
    await waitFor(() => expect(updated.length).toBeGreaterThan(0), WAIT)
    expect(created).toHaveLength(1)
    expect(updated[updated.length - 1]).toMatchObject({ id: 'srv-1', req: { body: 'second' } })
  }, 20000)

  it('resumes /compose?draft=<id> and saves back to it', async () => {
    await renderAt('/compose?draft=abc')
    await waitFor(() => expect((screen.getByPlaceholderText('Email subject') as HTMLInputElement).value).toBe('Resumed subject'), WAIT)
    expect(fetched).toContain('abc')
    expect((screen.getByPlaceholderText('recipient@example.com') as HTMLInputElement).value).toBe('resumed@cloistr.xyz')

    fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: 'edited' } })
    await waitFor(() => expect(updated.length).toBeGreaterThan(0), WAIT)
    expect(created).toHaveLength(0)
    expect(updated[updated.length - 1]).toMatchObject({ id: 'abc', req: { body: 'edited' } })
  }, 20000)

  it('deletes the server draft after a successful send', async () => {
    await renderAt('/compose?draft=abc')
    await waitFor(() => expect((screen.getByPlaceholderText('Email subject') as HTMLInputElement).value).toBe('Resumed subject'), WAIT)
    fireEvent.click(screen.getByText('Send'))
    await waitFor(() => expect(deleted).toEqual(['abc']), WAIT)
  }, 20000)
})

/** Every request body the server was ever sent for this draft. */
function everySavedBody(): string[] {
  return [...created.map((r) => r.body), ...updated.map((u) => u.req.body)]
}

describe('server drafts: encryption mode', () => {
  it('starts in the preferred encrypted mode and never saves plaintext', async () => {
    capabilities = async () => ({ data: { preferred_mode: 'e2e' } })
    await renderAt('/compose')
    await waitFor(() => expect((screen.getByDisplayValue('client') as HTMLInputElement).checked).toBe(true), WAIT)
    fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: 'secret plan' } })
    await waitFor(() => expect(created).toHaveLength(1), WAIT)
    expect(created[0]).toMatchObject({ encryption_mode: 'client', body: 'SEALED' })
    expect(everySavedBody()).not.toContain('secret plan')
  }, 20000)

  it('saves nothing to the server until the preference is known', async () => {
    capabilities = () => new Promise(() => {})
    await renderAt('/compose')
    fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: 'secret plan' } })
    await new Promise((r) => setTimeout(r, 4500))
    expect(created).toHaveLength(0)
    expect(updated).toHaveLength(0)
  }, 20000)

  it('type then switch: a plaintext draft is overwritten with its sealed form at once', async () => {
    recipientHasKey = true
    await renderAt('/compose')
    fireEvent.change(screen.getByPlaceholderText('recipient@example.com'), { target: { value: 'bob@cloistr.xyz' } })
    fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: 'secret plan' } })
    await waitFor(() => expect(created).toHaveLength(1), WAIT)
    expect(created[0]).toMatchObject({ encryption_mode: 'none', body: 'secret plan' })

    await waitFor(() => expect((screen.getByDisplayValue('client') as HTMLInputElement).disabled).toBe(false), WAIT)
    const switchedAt = Date.now()
    fireEvent.click(screen.getByDisplayValue('client'))
    await waitFor(() => expect(updated.length).toBeGreaterThan(0), WAIT)
    // Not on the 3 s typing debounce: the plaintext copy is replaced now.
    expect(Date.now() - switchedAt).toBeLessThan(1500)
    expect(updated[updated.length - 1]).toMatchObject({ id: 'srv-1', req: { encryption_mode: 'client', body: 'SEALED' } })
  }, 20000)

  it('type then switch before the first save: no plaintext is ever sent', async () => {
    recipientHasKey = true
    await renderAt('/compose')
    fireEvent.change(screen.getByPlaceholderText('recipient@example.com'), { target: { value: 'bob@cloistr.xyz' } })
    fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: 'secret plan' } })
    await waitFor(() => expect((screen.getByDisplayValue('client') as HTMLInputElement).disabled).toBe(false), WAIT)
    fireEvent.click(screen.getByDisplayValue('client'))
    await waitFor(() => expect(created).toHaveLength(1), WAIT)
    expect(created[0]).toMatchObject({ encryption_mode: 'client', body: 'SEALED' })
    expect(everySavedBody()).not.toContain('secret plan')
  }, 20000)

  it('switching to encrypted with no signer to seal scrubs the plaintext copy', async () => {
    recipientHasKey = true
    canSeal = false
    await renderAt('/compose')
    fireEvent.change(screen.getByPlaceholderText('recipient@example.com'), { target: { value: 'bob@cloistr.xyz' } })
    fireEvent.change(screen.getByPlaceholderText('Email subject'), { target: { value: 'Merger' } })
    fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: 'secret plan' } })
    await waitFor(() => expect(created).toHaveLength(1), WAIT)

    await waitFor(() => expect((screen.getByDisplayValue('client') as HTMLInputElement).disabled).toBe(false), WAIT)
    fireEvent.click(screen.getByDisplayValue('client'))
    await waitFor(() => expect(updated.length).toBeGreaterThan(0), WAIT)
    const last = updated[updated.length - 1]
    expect(last.id).toBe('srv-1')
    expect(last.req.body).toBe('')
    expect(last.req.subject).toBe('')
    // Drafts holds nothing of it now: signing out must ask, and nothing says "saved".
    await screen.findByText(/Not saved in Drafts/, undefined, WAIT)
    expect(unsentState()).toBe('unsaved')
    expect(screen.queryByText('Draft saved')).toBeNull()

    // Back to no encryption: it is saved again.
    fireEvent.click(screen.getByDisplayValue('none'))
    await waitFor(() => expect(unsentState()).toBe('saved'), WAIT)
    expect(updated[updated.length - 1].req.body).toBe('secret plan')
  }, 30000)

  it('attached files are never in a draft, and signing out is told so', async () => {
    await renderAt('/compose')
    const file = new File(['x'], 'plan.txt', { type: 'text/plain' })
    fireEvent.change(document.querySelector('input[type=file]') as HTMLInputElement, { target: { files: [file] } })
    await screen.findByText(/plan\.txt/)
    expect(unsentState()).toBe('unsaved')
    fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: 'see the plan' } })
    await waitFor(() => expect(unsentState()).toBe('saved-without-files'), WAIT)
  }, 20000)
})

describe('the copy on this device', () => {
  const stored = () => JSON.stringify([{ ...localStorage }, { ...sessionStorage }])
  const type = (text: string) => fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: text } })
  const subject = () => (screen.getByPlaceholderText('Email subject') as HTMLInputElement).value

  it('goes once the server has the text; a reload reopens the same draft', async () => {
    await renderAt('/compose')
    type('readable words')
    await waitFor(() => expect(stored()).toContain('readable words'), WAIT)
    await waitFor(() => expect(created).toHaveLength(1), WAIT)
    await waitFor(() => expect(stored()).not.toContain('readable words'), WAIT)

    cleanup()
    await renderAt('/compose')
    await waitFor(() => expect(subject()).toBe('Resumed subject'), WAIT)
    expect(fetched).toEqual(['srv-1'])
    type('edited')
    await waitFor(() => expect(updated[updated.length - 1]).toMatchObject({ id: 'srv-1', req: { body: 'edited' } }), WAIT)
    expect(created).toHaveLength(1)
  }, 30000)

  it('stays while the server cannot save', async () => {
    saveFails = true
    await renderAt('/compose')
    type('readable words')
    await screen.findByText(/could not be saved to the server/, {}, WAIT)
    expect(loadDraft('email_draft_compose')?.body).toBe('readable words')
  }, 20000)

  it('a draft that is gone from the server starts empty', async () => {
    await renderAt('/compose')
    type('readable words')
    await waitFor(() => expect(created).toHaveLength(1), WAIT)
    await waitFor(() => expect(stored()).not.toContain('readable words'), WAIT)
    cleanup()
    draftGone = true
    await renderAt('/compose')
    await waitFor(() => expect(fetched).toEqual(['srv-1']), WAIT)
    type('new message')
    await waitFor(() => expect(created).toHaveLength(2), WAIT)
    expect(updated).toHaveLength(0)
  }, 30000)

  async function savedAndLeft() {
    await renderAt('/compose')
    type('readable words')
    await waitFor(() => expect(created).toHaveLength(1), WAIT)
    await waitFor(() => expect(loadDraft('email_draft_compose')).toMatchObject({ serverId: 'srv-1', body: '' }), WAIT)
    cleanup()
  }

  it('text restored after a failed save goes to the same draft, not a second one', async () => {
    await renderAt('/compose')
    type('first')
    await waitFor(() => expect(created).toHaveLength(1), WAIT)
    await waitFor(() => expect(loadDraft('email_draft_compose')?.body).toBe(''), WAIT)
    type('first and more')
    await waitFor(() => expect(loadDraft('email_draft_compose')?.body).toBe('first and more'), WAIT)
    cleanup()
    await renderAt('/compose')
    type('first and more, again')
    await waitFor(() => expect(updated.some((u) => u.id === 'srv-1' && u.req.body === 'first and more, again')).toBe(true), WAIT)
    expect(created).toHaveLength(1)
  }, 30000)

  it('a reload while the server is down keeps the draft, says so, and tries again', async () => {
    await savedAndLeft()
    getStatus = 503
    await renderAt('/compose')
    expect((await screen.findByText(/draft could not be opened/, {}, WAIT)).textContent).toBeTruthy()
    expect(screen.getByPlaceholderText('Write your message...').matches(':disabled')).toBe(true)
    expect(loadDraft('email_draft_compose')?.serverId).toBe('srv-1')
    getStatus = 0
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))
    await waitFor(() => expect(subject()).toBe('Resumed subject'), WAIT)
    expect(screen.queryByText(/could not be opened/)).toBeNull()
    expect(screen.getByPlaceholderText('Write your message...').matches(':disabled')).toBe(false)
    expect(created).toHaveLength(1)
  }, 30000)

  it('or starts a new message, leaving the saved draft in Drafts', async () => {
    await savedAndLeft()
    getStatus = 503
    await renderAt('/compose')
    fireEvent.click(await screen.findByRole('button', { name: 'Start a new message' }, WAIT))
    type('something else')
    await waitFor(() => expect(created).toHaveLength(2), WAIT)
    expect(updated).toHaveLength(0)
    expect(deleted).toHaveLength(0)
  }, 30000)

  it('nothing can be typed while the draft is being reopened', async () => {
    await savedAndLeft()
    let release = () => {}
    holdGet = new Promise((r) => (release = r))
    await renderAt('/compose')
    expect(screen.getByPlaceholderText('Write your message...').matches(':disabled')).toBe(true)
    release()
    await waitFor(() => expect(subject()).toBe('Resumed subject'), WAIT)
    expect(screen.getByPlaceholderText('Write your message...').matches(':disabled')).toBe(false)
  }, 30000)

  it("a save answered after the account changed leaves the new account's draft alone", async () => {
    let release = () => {}
    holdSave = new Promise((r) => (release = r))
    await renderAt('/compose')
    type('readable words')
    await waitFor(() => expect(created).toHaveLength(1), WAIT)
    localStorage.setItem('user_pubkey', 'bob') // signed in on top, not signed out
    cleanup()
    claimDrafts('bob')
    const own = { to: '', cc: '', subject: 'bob own', body: 'x', encryptionMode: 'none' as const, showCc: false, savedAt: Date.now() }
    saveDraft('email_draft_compose', own)
    release()
    await new Promise((r) => setTimeout(r, 200))
    expect(loadDraft('email_draft_compose')).toMatchObject({ subject: 'bob own' })
    claimDrafts('me')
    expect(loadDraft('email_draft_compose')?.body).toBe('readable words')
  }, 30000)
})

describe('the signature', () => {
  afterEach(releaseAccount)
  it("is the account's own, not the one of somebody else in this browser", async () => {
    localStorage.setItem('email_signature@me', 'Ann')
    localStorage.setItem('email_signature@other', 'Bob')
    adoptAccount('me')
    await renderAt('/compose')
    await waitFor(() => expect(screen.getByDisplayValue(/Ann/)).toBeTruthy())
    expect(screen.queryByDisplayValue(/Bob/)).toBeNull()
  })
})
