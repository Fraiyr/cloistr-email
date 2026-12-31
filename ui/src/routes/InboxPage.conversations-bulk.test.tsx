// @vitest-environment jsdom
/** Several conversations at once in the Inbox: read, archive, delete with a question and Undo (R11). */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, useNavigate } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

const api = vi.hoisted(() => ({
  markRead: vi.fn(), markUnread: vi.fn(), archive: vi.fn(), delete: vi.fn(), peek: vi.fn(), restore: vi.fn(), bulk: vi.fn(),
}))
vi.mock('@cloistr/auth', async (orig) => ({ ...(await orig<typeof import('@cloistr/auth')>()), useNostrAuth: () => ({ signer: null }) }))
vi.mock('../lib/api', async (orig) => {
  const real = await orig<typeof import('../lib/api')>()
  const row = (n: number) => ({
    thread_id: `t${n}`, id: `m${n}`, message_count: 2, unread_count: 0, participants: [`p${n}@x.test`], from: `p${n}@x.test`, to: 'me@x.test',
    subject: `Subject ${n}`, folder: 'INBOX', created_at: '2026-12-29T10:00:00Z', is_encrypted: false,
  })
  return {
    ...real,
    emailAPI: { ...real.emailAPI, restore: api.restore, bulk: api.bulk },
    threadAPI: {
      ...real.threadAPI, ...api,
      list: async ({ page }: { page: number }) => ({ data: { total: 30, page, limit: 25, threads: page === 1 ? [row(1), row(2), row(3)] : [row(4)] } }),
    },
  }
})
import InboxPage from './InboxPage'

const message = (id: string, from: string, direction = 'received') => ({ id, from, direction })
beforeEach(() => {
  Object.values(api).forEach((f) => f.mockReset().mockResolvedValue({ data: { remaining: 0 } }))
  api.peek.mockImplementation(async (t: string) => ({
    data: { messages: [message(`${t}-a`, 'ann@x.test'), message(`${t}-b`, `${t}@x.test`), message(`${t}-draft`, 'me@x.test', 'draft')] },
  }))
})
afterEach(cleanup)

let go: ReturnType<typeof useNavigate>
function Nav() {
  go = useNavigate()
  return null
}
async function pickTwo(entries = ['/inbox']) {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={entries}><Nav /><InboxPage /></MemoryRouter>
    </QueryClientProvider>,
  )
  await screen.findByText('Subject 1')
  const boxes = screen.getAllByRole('button', { name: 'Select' })
  fireEvent.click(boxes[0])
  fireEvent.click(boxes[1])
  expect(screen.getByText('2 selected')).toBeTruthy()
}
const bar = () => within(screen.getByText(/selected/).closest('div') as HTMLElement)

describe('several conversations at once', () => {
  it.each([['Mark read', 'markRead'], ['Mark unread', 'markUnread'], ['Archive', 'archive']] as const)('%s', async (label, call) => {
    await pickTwo()
    fireEvent.click(bar().getByRole('button', { name: label }))
    await waitFor(() => expect(api[call].mock.calls.map((c) => c[0])).toEqual(['t1', 't2']))
    await waitFor(() => expect(screen.queryByText(/selected/)).toBeNull())
    // Conversation ids are not message ids.
    expect(api.bulk).not.toHaveBeenCalled()
  })

  it.each([
    ['the browser\'s Back', -1],
    ['another search', '/inbox?search=x'],
    ['a label', '/inbox?label=work'],
    ['another page', '/inbox?page=2'],
    ['another folder', '/inbox?folder=trash'],
  ] as const)('%s lets go of the selection, and of a question about it', async (_name, to) => {
    await pickTwo(['/inbox?search=before', '/inbox'])
    fireEvent.click(bar().getByRole('button', { name: 'Delete' }))
    await screen.findByRole('dialog')
    act(() => (typeof to === 'number' ? go(to) : go(to)))
    await waitFor(() => expect(screen.queryByText(/\d selected/)).toBeNull())
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(api.delete).not.toHaveBeenCalled()
  })

  it('Delete says how much goes, deletes exactly that, keeps drafts, and can be undone', async () => {
    await pickTwo()
    fireEvent.click(bar().getByRole('button', { name: 'Delete' }))
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByText(/2 conversations with 4 messages from 3 people/)).toBeTruthy()
    expect(api.delete).not.toHaveBeenCalled()
    fireEvent.click(dialog.getByRole('button', { name: 'Move to Trash' }))
    await waitFor(() => expect(api.delete.mock.calls).toEqual([['t1', ['t1-a', 't1-b']], ['t2', ['t2-a', 't2-b']]]))
    fireEvent.click(await screen.findByRole('button', { name: 'Undo' }))
    await waitFor(() => expect(api.restore.mock.calls.map((c) => c[0])).toEqual(['t1-a', 't1-b', 't2-a', 't2-b']))
  })

  it('says when one could not be deleted, and offers Undo for the others only', async () => {
    api.delete.mockImplementation(async (t: string) => (t === 't1' ? Promise.reject(new Error('503')) : { data: { remaining: 0 } }))
    await pickTwo()
    fireEvent.click(bar().getByRole('button', { name: 'Delete' }))
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Move to Trash' }))
    expect(await screen.findByText(/did not work for every message/)).toBeTruthy()
    fireEvent.click(await screen.findByRole('button', { name: 'Undo' }))
    await waitFor(() => expect(api.restore.mock.calls.map((c) => c[0])).toEqual(['t2-a', 't2-b']))
  })

  it('forgets the selection when another page is shown', async () => {
    await pickTwo()
    fireEvent.click(screen.getByRole('button', { name: 'Next' }))
    await screen.findByText('Subject 4')
    expect(screen.queryByText(/selected/)).toBeNull()
  })
})
