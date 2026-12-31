// @vitest-environment jsdom
/**
 * Draft Discard (R6): resuming a server draft (?draft=<id>) shows a Discard
 * button. Discard hard-deletes the server draft (DELETE
 * /api/v2/email/drafts/{id}), clears the local autosave slot, and leaves
 * compose. A fresh compose (no ?draft=) has nothing to discard, so the
 * button is not shown.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { claimDrafts, composeDraftKey, saveDraft } from '../lib/draft-autosave'

const calls = vi.hoisted(() => ({ deleteDraft: [] as string[] }))

vi.mock('@cloistr/auth', async (orig) => ({
  ...(await orig<typeof import('@cloistr/auth')>()),
  useNostrAuth: () => ({ signer: null }),
}))
vi.mock('../lib/server-draft', async (orig) => ({
  ...(await orig<typeof import('../lib/server-draft')>()),
  openServerDraft: async () => ({
    to: 'resumed@cloistr.xyz', cc: '', subject: 'Resumed subject', body: 'Resumed body', encryptionMode: 'none' as const,
  }),
}))
vi.mock('../lib/api', async (orig) => ({
  ...(await orig<typeof import('../lib/api')>()),
  emailAPI: {
    get: async (id: string) => ({ data: { id, to: ['resumed@cloistr.xyz'], subject: 'Resumed subject', body: 'Resumed body', is_encrypted: false } }),
    deleteDraft: async (id: string) => { calls.deleteDraft.push(id); return { data: {} } },
    send: async () => ({ data: { status: 'sent' } }),
  },
  keyAPI: { discover: async () => ({ data: { found: false } }) },
  encryptionAPI: { getCapabilities: async () => ({ data: { preferred_mode: 'none' } }) },
}))

beforeEach(() => {
  calls.deleteDraft.length = 0
  localStorage.clear()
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

describe('ComposePage Discard', () => {
  it('is not shown on a fresh compose (no draft to discard)', async () => {
    await renderAt('/compose')
    await screen.findByPlaceholderText('Email subject')
    expect(screen.queryByRole('button', { name: 'Discard' })).toBeNull()
  })

  it('hard-deletes the server draft and clears the local autosave slot', async () => {
    const draftKey = composeDraftKey({})
    saveDraft(draftKey, { to: 'resumed@cloistr.xyz', cc: '', subject: 'Resumed subject', body: 'Resumed body', encryptionMode: 'none', showCc: false, savedAt: Date.now() })
    expect(localStorage.getItem(`${draftKey}@me`)).not.toBeNull()

    await renderAt('/compose?draft=abc')
    await waitFor(() => expect((screen.getByPlaceholderText('Email subject') as HTMLInputElement).value).toBe('Resumed subject'))

    fireEvent.click(screen.getByRole('button', { name: 'Discard' }))
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Cancel' }))
    expect(calls.deleteDraft).toEqual([])
    fireEvent.click(screen.getByRole('button', { name: 'Discard' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Discard draft' }))
    await waitFor(() => expect(calls.deleteDraft).toEqual(['abc']))
    expect(localStorage.getItem(`${draftKey}@me`)).toBeNull()
  })
})
