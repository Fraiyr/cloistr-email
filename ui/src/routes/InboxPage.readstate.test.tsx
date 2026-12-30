// @vitest-environment jsdom
/**
 * Read state from the Inbox list (now a list of conversations — R24):
 * - the dot on a row says what clicking it does: an unread row marks read,
 *   a read row marks unread (it used to send the opposite);
 * - "Show subjects" reads protected subjects without marking mail read.
 * Each fixture here is a single-message conversation (thread_id === id),
 * same as a message no one has replied to yet.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

const calls = vi.hoisted(() => ({ markRead: [] as string[], markUnread: [] as string[], get: [] as string[], peek: [] as string[] }))

vi.mock('@cloistr/auth', async (orig) => ({
  ...(await orig<typeof import('@cloistr/auth')>()),
  useNostrAuth: () => ({ signer: null }),
}))

vi.mock('../lib/client-signer', () => ({
  clientModeSigner: () => ({ nip44Decrypt: async () => '' }),
}))

vi.mock('../lib/protected-headers', async (orig) => ({
  ...(await orig<typeof import('../lib/protected-headers')>()),
  cachedProtectedSubject: () => undefined,
}))

vi.mock('../lib/api', async (orig) => {
  const real = await orig<typeof import('../lib/api')>()
  const { ENCRYPTED_SUBJECT_PLACEHOLDER } = await import('../lib/protected-headers')
  const base = { from: 'a@example.org', folder: 'INBOX', created_at: '2026-12-29T10:00:00Z', message_count: 1, participants: ['a@example.org'] }
  return {
    ...real,
    emailAPI: {
      ...real.emailAPI,
      get: async (id: string) => { calls.get.push(id); return { data: { id } } },
      peek: async (id: string) => { calls.peek.push(id); return { data: { id } } },
    },
    threadAPI: {
      ...real.threadAPI,
      list: async () => ({
        data: {
          threads: [
            { ...base, id: 'unread1', thread_id: 'unread1', subject: 'unread one', is_encrypted: false, unread_count: 1 },
            { ...base, id: 'read1', thread_id: 'read1', subject: 'read one', is_encrypted: false, unread_count: 0, read_at: '2026-12-29T10:01:00Z' },
            { ...base, id: 'enc1', thread_id: 'enc1', subject: ENCRYPTED_SUBJECT_PLACEHOLDER, is_encrypted: true, unread_count: 1 },
          ],
          total: 3, page: 1, limit: 25,
        },
      }),
      markRead: async (id: string) => { calls.markRead.push(id); return { data: {} } },
      markUnread: async (id: string) => { calls.markUnread.push(id); return { data: {} } },
    },
  }
})

beforeEach(() => {
  calls.markRead.length = 0
  calls.markUnread.length = 0
  calls.get.length = 0
  calls.peek.length = 0
})
afterEach(cleanup)

async function renderInbox() {
  const { default: InboxPage } = await import('./InboxPage')
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={['/inbox']}>
        <InboxPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  await screen.findByText('unread one')
}

describe('Inbox read state', () => {
  it('marks an unread row read and a read row unread', async () => {
    await renderInbox()
    const markRead = screen.getAllByRole('button', { name: 'Mark read' })
    const markUnread = screen.getAllByRole('button', { name: 'Mark unread' })
    fireEvent.click(markRead[0])
    fireEvent.click(markUnread[0])
    await waitFor(() => {
      expect(calls.markRead).toEqual(['unread1'])
      expect(calls.markUnread).toEqual(['read1'])
    })
  })

  it('reads protected subjects without marking mail read', async () => {
    await renderInbox()
    fireEvent.click(await screen.findByRole('button', { name: /show subjects/i }))
    await waitFor(() => expect(calls.peek).toEqual(['enc1']))
    expect(calls.get).toEqual([])
  })
})
