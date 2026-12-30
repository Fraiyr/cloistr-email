// @vitest-environment jsdom
/**
 * Trash (R6) on the single-message page:
 * - Delete moves the message to Trash at once (no window.confirm) and shows
 *   an Undo toast; Undo calls restore with this message's id.
 * - A message whose status is "deleted" (opened from the Trash tab) shows
 *   Restore / Delete forever instead of Archive / Delete.
 * - Delete forever asks in an in-app dialog, never window.confirm, and only
 *   calls the API after the user confirms; Cancel calls nothing.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

const calls = vi.hoisted(() => ({
  restore: [] as string[],
  deleteForever: [] as string[],
  del: [] as string[],
}))

vi.mock('@cloistr/auth', async (orig) => ({
  ...(await orig<typeof import('@cloistr/auth')>()),
  useNostrAuth: () => ({ signer: null }),
}))

const LIVE_EMAIL = {
  id: 'e1',
  from: 'alice@example.org',
  to: ['me@cloistr.xyz'],
  subject: 'hello',
  body: 'hi',
  is_encrypted: false,
  folder: 'INBOX',
  created_at: '2026-10-29T10:00:00Z',
}

const TRASHED_EMAIL = {
  ...LIVE_EMAIL,
  id: 'e2',
  status: 'deleted',
  deleted_at: '2026-10-30T10:00:00Z',
}

vi.mock('../lib/api', async (orig) => {
  const real = await orig<typeof import('../lib/api')>()
  return {
    ...real,
    emailAPI: {
      ...real.emailAPI,
      get: async (id: string) => ({ data: id === 'e2' ? TRASHED_EMAIL : LIVE_EMAIL }),
      delete: async (id: string) => { calls.del.push(id); return { data: { status: 'deleted' } } },
      restore: async (id: string) => { calls.restore.push(id); return { data: { status: 'restored' } } },
      deleteForever: async (id: string) => { calls.deleteForever.push(id); return { data: { status: 'deleted_forever' } } },
    },
  }
})

beforeEach(() => {
  calls.restore.length = 0
  calls.deleteForever.length = 0
  calls.del.length = 0
})
afterEach(cleanup)

async function renderEmail(id: string) {
  const { default: EmailPage } = await import('./EmailPage')
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[`/emails/${id}`]}>
        <Routes>
          <Route path="/emails/:id" element={<EmailPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('EmailPage Delete -> Trash (no native confirm)', () => {
  it('never calls window.confirm on Delete', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm')
    await renderEmail('e1')
    fireEvent.click(await screen.findByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(calls.del).toEqual(['e1']))
    expect(confirmSpy).not.toHaveBeenCalled()
  })

  it('shows an Undo toast after Delete, and Undo restores the same id', async () => {
    await renderEmail('e1')
    fireEvent.click(await screen.findByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(calls.del).toEqual(['e1']))
    const toast = await screen.findByRole('status')
    expect(toast.textContent).toMatch(/Moved to Trash/)
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    await waitFor(() => expect(calls.restore).toEqual(['e1']))
  })
})

describe('EmailPage on a message already in Trash', () => {
  it('shows Restore and Delete forever instead of Archive/Delete', async () => {
    await renderEmail('e2')
    await screen.findByText('hello')
    expect(screen.getByRole('button', { name: 'Restore' })).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Delete forever' })).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Archive' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Delete' })).toBeNull()
  })

  it('Restore calls the restore endpoint with this id', async () => {
    await renderEmail('e2')
    fireEvent.click(await screen.findByRole('button', { name: 'Restore' }))
    await waitFor(() => expect(calls.restore).toEqual(['e2']))
  })

  it('Delete forever opens a dialog and calls nothing until confirmed; Cancel calls nothing', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm')
    await renderEmail('e2')
    fireEvent.click(await screen.findByRole('button', { name: 'Delete forever' }))
    const dialog = await screen.findByRole('dialog')
    expect(calls.deleteForever).toEqual([])
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(calls.deleteForever).toEqual([])
    expect(confirmSpy).not.toHaveBeenCalled()
  })

  it('Delete forever calls the API only after confirming in the dialog', async () => {
    await renderEmail('e2')
    fireEvent.click(await screen.findByRole('button', { name: 'Delete forever' }))
    const dialog = await screen.findByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Delete forever' }))
    await waitFor(() => expect(calls.deleteForever).toEqual(['e2']))
  })
})
