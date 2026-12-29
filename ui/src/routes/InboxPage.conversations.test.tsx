// @vitest-environment jsdom
/**
 * Inbox conversation rows (R24): one row per conversation, with the message
 * count shown when above 1, and the row linking to /conversations/:threadId.
 */
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

vi.mock('@cloistr/auth', async (orig) => ({
  ...(await orig<typeof import('@cloistr/auth')>()),
  useNostrAuth: () => ({ signer: null }),
}))

vi.mock('../lib/client-signer', () => ({
  clientModeSigner: () => null,
}))

vi.mock('../lib/api', async (orig) => {
  const real = await orig<typeof import('../lib/api')>()
  return {
    ...real,
    threadAPI: {
      ...real.threadAPI,
      list: async () => ({
        data: {
          threads: [
            {
              thread_id: 'thread-abc',
              id: 'msg-newest',
              message_count: 4,
              unread_count: 2,
              participants: ['alice@example.org', 'bob@example.org'],
              from: 'bob@example.org',
              subject: 'Project kickoff',
              folder: 'INBOX',
              created_at: '2026-12-03T10:00:00Z',
              is_encrypted: false,
            },
            {
              thread_id: 'single-1',
              id: 'single-1',
              message_count: 1,
              unread_count: 0,
              participants: ['carol@example.org'],
              from: 'carol@example.org',
              subject: 'Just one message',
              folder: 'INBOX',
              created_at: '2026-12-01T10:00:00Z',
              is_encrypted: false,
              read_at: '2026-12-01T10:05:00Z',
            },
          ],
          total: 2, page: 1, limit: 25,
        },
      }),
    },
  }
})

afterEach(cleanup)

describe('Inbox conversation rows', () => {
  it('shows a message count badge only when there is more than one message', async () => {
    const { default: InboxPage } = await import('./InboxPage')
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/inbox']}>
          <InboxPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    await screen.findByText('Project kickoff')
    expect(screen.getByText('4')).toBeTruthy()
    expect(screen.getByText('Just one message')).toBeTruthy()
    expect(screen.queryByText('1')).toBeNull()
  })

  it('links a conversation row to /conversations/:threadId', async () => {
    const { default: InboxPage } = await import('./InboxPage')
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/inbox']}>
          <InboxPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    const link = (await screen.findByText('Project kickoff')).closest('a')
    expect(link?.getAttribute('href')).toBe('/conversations/thread-abc')
  })
})
