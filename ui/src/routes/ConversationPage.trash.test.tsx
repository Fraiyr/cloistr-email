// @vitest-environment jsdom
/**
 * Trash (R6) on the conversation page: Delete asks, naming how much goes and
 * whose, moves it to Trash and shows an Undo toast; Undo restores
 * every message id in the conversation (Trash lists messages singly, so a
 * conversation restore is one call per message).
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

const calls = vi.hoisted(() => ({ deleteThread: [] as string[][], restore: [] as string[] }))

vi.mock('@cloistr/auth', async (orig) => ({
  ...(await orig<typeof import('@cloistr/auth')>()),
  useNostrAuth: () => ({ signer: null }),
}))
vi.mock('../lib/client-signer', () => ({ clientModeSigner: () => null }))

const THREAD = {
  thread_id: 't1',
  messages: [
    {
      id: 'm1', from: 'alice@example.org', to: ['me@cloistr.xyz'], cc: [], subject: 'Hi',
      body: 'first', is_encrypted: false, requires_client_decryption: false, thread_id: 't1',
      new_participant: false, folder: 'INBOX', created_at: '2026-12-01T10:00:00Z',
    },
    {
      id: 'm2', from: 'alice@example.org', to: ['me@cloistr.xyz'], cc: [], subject: 'Re: Hi',
      body: 'second', is_encrypted: false, requires_client_decryption: false, thread_id: 't1',
      new_participant: false, folder: 'INBOX', created_at: '2026-12-02T10:00:00Z',
    },
  ],
}

vi.mock('../lib/api', async (orig) => {
  const real = await orig<typeof import('../lib/api')>()
  return {
    ...real,
    threadAPI: {
      ...real.threadAPI,
      get: async () => ({ data: THREAD }),
      peek: async () => ({ data: THREAD }),
      markRead: async () => ({ data: {} }),
      markUnread: async () => ({ data: {} }),
      delete: async (id: string, ids: string[]) => { calls.deleteThread.push([id, ...ids]); return { data: { remaining: 0 } } },
    },
    emailAPI: {
      ...real.emailAPI,
      restore: async (id: string) => { calls.restore.push(id); return { data: { status: 'restored' } } },
    },
  }
})

beforeEach(() => {
  calls.deleteThread.length = 0
  calls.restore.length = 0
})
afterEach(cleanup)

async function renderConversation() {
  const { default: ConversationPage } = await import('./ConversationPage')
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={['/conversations/t1']}>
        <Routes>
          <Route path="/conversations/:threadId" element={<ConversationPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
  await screen.findByText('first')
}

describe('ConversationPage Delete -> Trash', () => {
  it('does nothing when the question is declined', async () => {
    const ask = vi.spyOn(window, 'confirm').mockReturnValue(false)
    await renderConversation()
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    expect(ask).toHaveBeenCalled()
    expect(calls.deleteThread).toEqual([])
    expect(screen.queryByRole('status')).toBeNull()
  })

  it('shows an Undo toast after Delete, and Undo restores every message id', async () => {
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    await renderConversation()
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(calls.deleteThread).toEqual([['t1', 'm1', 'm2']]))
    const toast = await screen.findByRole('status')
    expect(toast.textContent).toMatch(/Moved to Trash/)
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    await waitFor(() => expect(calls.restore.sort()).toEqual(['m1', 'm2']))
  })
})
