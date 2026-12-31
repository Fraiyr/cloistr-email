// @vitest-environment jsdom
/**
 * InboxPage bulk-action tests:
 *   - selecting two rows reveals the bulk action bar
 *   - each bulk button calls emailAPI.bulk with both ids and the right action string
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import InboxPage from './InboxPage'

// ── Hoisted spies ─────────────────────────────────────────────────────────────
const mockList = vi.hoisted(() => vi.fn())
const mockBulk = vi.hoisted(() => vi.fn())

vi.mock('@cloistr/auth', async (orig) => ({
  ...(await orig<typeof import('@cloistr/auth')>()),
  useNostrAuth: () => ({ signer: null }),
}))

vi.mock('../lib/api', async (orig) => {
  const real = await orig<typeof import('../lib/api')>()
  return {
    ...real,
    emailAPI: {
      ...real.emailAPI,
      list: mockList,
      bulk: mockBulk,
    },
  }
})

afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})

// ── Fixtures ──────────────────────────────────────────────────────────────────

const TWO_EMAILS = [
  {
    id: 'e1',
    from: 'alice@example.com',
    to: ['me@cloistr.xyz'],
    subject: 'First email',
    body: 'body1',
    is_encrypted: false,
    folder: 'archive',
    created_at: '2026-01-01T10:00:00Z',
    read_at: '2026-01-01T10:05:00Z',
  },
  {
    id: 'e2',
    from: 'bob@example.com',
    to: ['me@cloistr.xyz'],
    subject: 'Second email',
    body: 'body2',
    is_encrypted: false,
    folder: 'archive',
    created_at: '2026-01-01T11:00:00Z',
    read_at: '2026-01-01T11:05:00Z',
  },
]

function makeQC() {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } })
}

function renderInbox() {
  return render(
    <QueryClientProvider client={makeQC()}>
      <MemoryRouter initialEntries={['/?folder=archive']}>
        <Routes>
          <Route path="/" element={<InboxPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

// Wait for both emails to appear, then select them both.
// Captures both Select buttons before the first click changes aria-label.
async function selectBothEmails() {
  await screen.findByText('First email')
  await screen.findByText('Second email')
  const [btn1, btn2] = screen.getAllByRole('button', { name: 'Select' })
  fireEvent.click(btn1)
  fireEvent.click(btn2)
}

// The bulk bar contains "N selected" text; scope queries to it so they
// don't match the identical per-row quick-action button labels.
function getBulkBar() {
  return screen.getByText(/selected/).closest('div') as HTMLElement
}

// ── Tests ─────────────────────────────────────────────────────────────────────

describe('InboxPage bulk actions', () => {
  beforeEach(() => {
    mockList.mockResolvedValue({
      data: { emails: TWO_EMAILS, total: 2, page: 1, limit: 25 },
    })
    mockBulk.mockResolvedValue({ data: {} })
  })

  it('selecting two rows shows the bulk action bar', async () => {
    renderInbox()
    await selectBothEmails()
    expect(screen.queryByText(/2 selected/i)).toBeTruthy()
    expect(screen.queryByText('Mark read')).toBeTruthy()
  })

  it('"Mark read" calls emailAPI.bulk with both ids and action "read"', async () => {
    renderInbox()
    await selectBothEmails()
    fireEvent.click(within(getBulkBar()).getByRole('button', { name: 'Mark read' }))
    await waitFor(() =>
      expect(mockBulk).toHaveBeenCalledWith(['e1', 'e2'], 'read', undefined),
    )
  })

  it('"Mark unread" calls emailAPI.bulk with both ids and action "unread"', async () => {
    renderInbox()
    await selectBothEmails()
    fireEvent.click(within(getBulkBar()).getByRole('button', { name: 'Mark unread' }))
    await waitFor(() =>
      expect(mockBulk).toHaveBeenCalledWith(['e1', 'e2'], 'unread', undefined),
    )
  })

  it('"Archive" calls emailAPI.bulk with both ids and action "archive"', async () => {
    renderInbox()
    await selectBothEmails()
    fireEvent.click(within(getBulkBar()).getByRole('button', { name: 'Archive' }))
    await waitFor(() =>
      expect(mockBulk).toHaveBeenCalledWith(['e1', 'e2'], 'archive', undefined),
    )
  })

  it('"Delete" calls emailAPI.bulk with both ids and action "delete"', async () => {
    renderInbox()
    await selectBothEmails()
    fireEvent.click(within(getBulkBar()).getByRole('button', { name: 'Delete' }))
    await waitFor(() =>
      expect(mockBulk).toHaveBeenCalledWith(['e1', 'e2'], 'delete', undefined),
    )
  })
})
