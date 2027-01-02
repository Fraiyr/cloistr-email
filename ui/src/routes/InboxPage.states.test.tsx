// @vitest-environment jsdom
/**
 * InboxPage render-state tests:
 *   - loading skeleton visible while the list fetch is pending
 *   - empty-folder text
 *   - empty-search text
 *   - error text when emailAPI.list rejects
 */
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import InboxPage from './InboxPage'

// ── Hoisted spy so the vi.mock factory can close over it ──────────────────────
const mockList = vi.hoisted(() => vi.fn())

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
    },
    threadAPI: { ...real.threadAPI, list: mockList },
  }
})

afterEach(cleanup)

// ── Helpers ───────────────────────────────────────────────────────────────────

function makeQC() {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } })
}

function renderInbox(initialEntry = '/') {
  const qc = makeQC()
  return {
    qc,
    ...render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={[initialEntry]}>
          <Routes>
            <Route path="/" element={<InboxPage />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    ),
  }
}

const EMPTY_LIST = { data: { emails: [], threads: [], total: 0, page: 1, limit: 25 } }

// ── Tests ─────────────────────────────────────────────────────────────────────

describe('InboxPage states', () => {
  it('shows loading skeleton while the list promise is pending', () => {
    // promise that never resolves → isLoading stays true
    mockList.mockReturnValue(new Promise(() => {}))
    const { container } = renderInbox()
    // 5 skeleton rows each carry the animate-pulse class
    expect(container.querySelectorAll('.animate-pulse').length).toBeGreaterThanOrEqual(1)
  })

  it('shows "No emails in" text when the inbox is empty', async () => {
    mockList.mockResolvedValue(EMPTY_LIST)
    renderInbox('/?folder=inbox')
    await screen.findByText(/No emails in/i)
  })

  it('shows "No emails match your search" when a search returns no results', async () => {
    mockList.mockResolvedValue(EMPTY_LIST)
    renderInbox('/?search=noresults')
    await screen.findByText(/No emails match your search/i)
  })

  it('shows an error message when the list cannot be loaded', async () => {
    mockList.mockRejectedValue(new Error('500 Internal Server Error'))
    renderInbox()
    // Current text: "Error loading emails. Please try again."
    await waitFor(() => {
      expect(screen.queryByText(/Error loading emails/i)).toBeTruthy()
    })
  })
})
