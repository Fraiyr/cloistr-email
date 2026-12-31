// @vitest-environment jsdom
/** The conversation list is searched, filtered and ruled like any other list. */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { saveFilterRules, type FilterRule } from '../lib/filters'
import { adoptAccount } from '../lib/page-account'

const asked = vi.hoisted(() => [] as Record<string, unknown>[])
vi.mock('@cloistr/auth', async (orig) => ({ ...(await orig<typeof import('@cloistr/auth')>()), useNostrAuth: () => ({ signer: null }) }))
vi.mock('../lib/api', async (orig) => {
  const real = await orig<typeof import('../lib/api')>()
  return {
    ...real,
    threadAPI: {
      ...real.threadAPI,
      list: async (params: Record<string, unknown>) => {
        asked.push(params)
        return {
          data: {
            total: 1, page: 1, limit: 25,
            threads: [{
              thread_id: 't1', id: 'm1', message_count: 2, unread_count: 1, participants: ['shop@store.test'], from: 'shop@store.test',
              to: 'alice@cloistr.xyz, team@cloistr.xyz', subject: 'Invoice', folder: 'INBOX', created_at: '2026-12-29T10:00:00Z', is_encrypted: false,
            }],
          },
        }
      },
    },
  }
})

beforeEach(() => { asked.length = 0; localStorage.clear(); adoptAccount('a'.repeat(64)) })
afterEach(cleanup)

async function inbox(query: string) {
  const { default: InboxPage } = await import('./InboxPage')
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={[`/inbox?${query}`]}><InboxPage /></MemoryRouter>
    </QueryClientProvider>,
  )
  await screen.findByText('Invoice')
}
const rule = (r: Partial<FilterRule>): FilterRule => ({
  id: r.action!, name: 'r', from: '', to: '', subject: '', hasAttachment: false, action: 'label', actionValue: '', enabled: true, createdAt: 1, ...r,
})

describe('conversation list', () => {
  it('passes search words, operators and labels on', async () => {
    await inbox(`label=work&search=${encodeURIComponent('from:shop has:attachment is:unread is:starred after:2026-01-01 before:2026-12-31')}`)
    expect(asked[0]).toMatchObject({ folder: 'INBOX', label: 'work', from: 'shop', has_attachment: true, unread: true, starred: true })
    expect(asked[0].after).toBeTruthy()
    expect(asked[0].before).toBeTruthy()
    cleanup()
    asked.length = 0
    await inbox('search=lunch')
    await waitFor(() => expect(asked[0]).toMatchObject({ search: 'lunch', folder: 'INBOX' }))
  })

  it('applies the user\'s rules, also those on the recipient', async () => {
    saveFilterRules([
      rule({ to: 'team@', action: 'label', actionValue: 'Team' }),
      rule({ from: 'shop@', action: 'star' }),
      rule({ subject: 'invoice', action: 'markRead' }),
    ])
    await inbox('')
    expect(screen.getByText('Team')).toBeTruthy()
    expect(screen.getByTitle('Starred')).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Mark unread' })).toBeTruthy()
  })
})
