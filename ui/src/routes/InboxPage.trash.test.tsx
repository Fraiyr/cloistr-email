// @vitest-environment jsdom
/**
 * Trash (R6) on the Inbox page's folder tabs:
 * - the Trash tab lists deleted mail with per-row Restore / Delete forever,
 *   and an Empty Trash button — both destructive actions go through an
 *   in-app confirmation dialog, never window.confirm, and only call the API
 *   once confirmed; Cancel calls nothing;
 * - the Drafts tab's rows get a hard Delete, through the same dialog;
 * - bulk Delete (any non-Inbox flat list, e.g. Starred) moves to Trash at
 *   once with no window.confirm, and shows an Undo toast that restores every
 *   selected id.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

const calls = vi.hoisted(() => ({
  restore: [] as string[],
  deleteForever: [] as string[],
  emptyTrash: 0,
  deleteDraft: [] as string[],
  bulk: [] as { ids: string[]; action: string }[],
}))

vi.mock('@cloistr/auth', async (orig) => ({
  ...(await orig<typeof import('@cloistr/auth')>()),
  useNostrAuth: () => ({ signer: null }),
}))
vi.mock('../lib/client-signer', () => ({ clientModeSigner: () => null }))
vi.mock('../lib/protected-headers', async (orig) => ({
  ...(await orig<typeof import('../lib/protected-headers')>()),
  cachedProtectedSubject: () => undefined,
}))

const TRASH_EMAILS = [
  { id: 'tr1', from: 'alice@example.org', to: ['me@cloistr.xyz'], subject: 'Trashed one', is_encrypted: false, folder: 'INBOX', created_at: '2026-12-20T10:00:00Z', status: 'deleted' },
]
const DRAFT_EMAILS = [
  { id: 'd1', from: 'me@cloistr.xyz', to: ['bob@example.org'], subject: 'Draft one', is_encrypted: false, folder: 'DRAFTS', created_at: '2026-12-21T10:00:00Z' },
]
const STARRED_EMAILS = [
  { id: 's1', from: 'alice@example.org', to: ['me@cloistr.xyz'], subject: 'Starred one', is_encrypted: false, folder: 'INBOX', created_at: '2026-12-22T10:00:00Z', is_starred: true },
]

vi.mock('../lib/api', async (orig) => {
  const real = await orig<typeof import('../lib/api')>()
  return {
    ...real,
    emailAPI: {
      ...real.emailAPI,
      list: async (params?: { status?: string; direction?: string; starred?: boolean }) => {
        if (params?.status === 'deleted') return { data: { emails: TRASH_EMAILS, total: 1, page: 1, limit: 25 } }
        if (params?.direction === 'draft') return { data: { emails: DRAFT_EMAILS, total: 1, page: 1, limit: 25 } }
        if (params?.starred) return { data: { emails: STARRED_EMAILS, total: 1, page: 1, limit: 25 } }
        return { data: { emails: [], total: 0, page: 1, limit: 25 } }
      },
      restore: async (id: string) => { calls.restore.push(id); return { data: { status: 'restored' } } },
      deleteForever: async (id: string) => { calls.deleteForever.push(id); return { data: { deleted: 1, kept: [], remaining: 0, before: '' } } },
      emptyTrash: async () => { calls.emptyTrash++; return { data: { deleted: 1, kept: [], remaining: 0, before: '' } } },
      deleteDraft: async (id: string) => { calls.deleteDraft.push(id); return { data: {} } },
      bulk: async (ids: string[], action: string) => { calls.bulk.push({ ids, action }); return { data: { status: 'ok' } } },
    },
  }
})

beforeEach(() => {
  localStorage.clear()
  calls.restore.length = 0
  calls.deleteForever.length = 0
  calls.emptyTrash = 0
  calls.deleteDraft.length = 0
  calls.bulk.length = 0
})
afterEach(cleanup)

async function renderInbox(initialPath: string) {
  const { default: InboxPage } = await import('./InboxPage')
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[initialPath]}>
        <InboxPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('Trash tab', () => {
  it('shows Restore and Delete forever per row; Restore calls the restore endpoint', async () => {
    await renderInbox('/inbox?folder=trash')
    await screen.findByText('Trashed one')
    fireEvent.click(screen.getByRole('button', { name: 'Restore' }))
    await waitFor(() => expect(calls.restore).toEqual(['tr1']))
  })

  it('Delete forever asks first: no window.confirm, nothing happens until confirmed, Cancel calls nothing', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm')
    await renderInbox('/inbox?folder=trash')
    await screen.findByText('Trashed one')
    fireEvent.click(screen.getByRole('button', { name: 'Delete forever' }))
    const dialog = await screen.findByRole('dialog')
    expect(calls.deleteForever).toEqual([])
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(calls.deleteForever).toEqual([])
    expect(confirmSpy).not.toHaveBeenCalled()

    fireEvent.click(screen.getByRole('button', { name: 'Delete forever' }))
    const dialog2 = await screen.findByRole('dialog')
    fireEvent.click(within(dialog2).getByRole('button', { name: 'Delete forever' }))
    await waitFor(() => expect(calls.deleteForever).toEqual(['tr1']))
  })

  it('Empty Trash asks first and only calls the API once confirmed', async () => {
    await renderInbox('/inbox?folder=trash')
    await screen.findByText('Trashed one')
    fireEvent.click(screen.getByRole('button', { name: 'Empty Trash' }))
    const dialog = await screen.findByRole('dialog')
    expect(calls.emptyTrash).toBe(0)
    fireEvent.click(within(dialog).getByRole('button', { name: 'Empty Trash' }))
    await waitFor(() => expect(calls.emptyTrash).toBe(1))
  })
})

describe('Drafts tab', () => {
  it('Delete is hard and goes through the confirm dialog', async () => {
    await renderInbox('/inbox?folder=drafts')
    await screen.findByText('Draft one')
    fireEvent.click(screen.getByRole('button', { name: 'Delete draft' }))
    const dialog = await screen.findByRole('dialog')
    expect(calls.deleteDraft).toEqual([])
    fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(calls.deleteDraft).toEqual(['d1']))
  })
})

describe('Bulk Delete (flat list, e.g. Starred)', () => {
  it('moves to Trash at once with no window.confirm, then shows an Undo toast that restores every id', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm')
    await renderInbox('/inbox?folder=starred')
    await screen.findByText('Starred one')
    fireEvent.click(screen.getByRole('button', { name: 'Select' }))
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(calls.bulk).toEqual([{ ids: ['s1'], action: 'delete' }]))
    expect(confirmSpy).not.toHaveBeenCalled()
    const toast = await screen.findByRole('status')
    expect(toast.textContent).toMatch(/Moved to Trash/)
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    await waitFor(() => expect(calls.restore).toEqual(['s1']))
  })
})

describe('Trash, first opening', () => {
  it('says once why older mail is there', async () => {
    await renderInbox('/inbox?folder=trash')
    await screen.findByText('Trashed one')
    expect(screen.getByText(/Messages you deleted earlier were kept\. Empty Trash removes them for good\./)).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Got it' }))
    expect(screen.queryByText(/deleted earlier were kept/)).toBeNull()
    cleanup()
    await renderInbox('/inbox?folder=trash')
    await screen.findByText('Trashed one')
    expect(screen.queryByText(/deleted earlier were kept/)).toBeNull()
  })
})

describe('Bulk Delete of drafts', () => {
  it('asks first, and offers no Undo', async () => {
    await renderInbox('/inbox?folder=drafts')
    await screen.findByText('Draft one')
    fireEvent.click(screen.getByRole('button', { name: 'Select' }))
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    const dialog = await screen.findByRole('dialog')
    expect(calls.bulk).toEqual([])
    fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(calls.bulk).toEqual([{ ids: ['d1'], action: 'delete' }]))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.queryByRole('button', { name: 'Undo' })).toBeNull()
  })
})
