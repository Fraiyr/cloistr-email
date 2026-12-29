// @vitest-environment jsdom
/**
 * EmailPage action tests:
 *   - Star calls emailAPI.star(id, true)
 *   - Archive calls emailAPI.archive(id) and navigates to /inbox
 *   - Delete uses window.confirm and calls emailAPI.delete only after confirming
 *   - Delete does NOT call emailAPI.delete when confirm is cancelled
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import EmailPage from './EmailPage'

// ── Hoisted spies ─────────────────────────────────────────────────────────────
const mockGet     = vi.hoisted(() => vi.fn())
const mockStar    = vi.hoisted(() => vi.fn())
const mockArchive = vi.hoisted(() => vi.fn())
const mockDelete  = vi.hoisted(() => vi.fn())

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
      get:     mockGet,
      star:    mockStar,
      archive: mockArchive,
      delete:  mockDelete,
    },
  }
})

afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})

// ── Fixtures ──────────────────────────────────────────────────────────────────

const BASE_EMAIL = {
  id: 'act1',
  from: 'alice@example.com',
  to: ['me@cloistr.xyz'],
  subject: 'Action test subject',
  body: 'Hello action test',
  is_encrypted: false,
  is_starred: false,
  folder: 'INBOX',
  created_at: '2026-06-15T09:00:00Z',
}

function makeQC() {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } })
}

// Renders EmailPage at /emails/act1 with an optional sentinel at /inbox.
function renderEmailPage() {
  return render(
    <QueryClientProvider client={makeQC()}>
      <MemoryRouter initialEntries={['/emails/act1']}>
        <Routes>
          <Route path="/emails/:id" element={<EmailPage />} />
          <Route path="/inbox"      element={<div>inbox-sentinel</div>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

// Wait for the page to finish loading (subject heading appears).
async function waitForLoad() {
  await screen.findByText('Action test subject')
}

// ── Tests ─────────────────────────────────────────────────────────────────────

describe('EmailPage actions', () => {
  beforeEach(() => {
    mockGet.mockResolvedValue({ data: BASE_EMAIL })
    mockStar.mockResolvedValue({ data: {} })
    mockArchive.mockResolvedValue({ data: {} })
    mockDelete.mockResolvedValue({ data: {} })
  })

  it('Star button calls emailAPI.star(id, true) for an unstarred email', async () => {
    renderEmailPage()
    await waitForLoad()
    // The button aria-label is "Star" when email is not starred
    fireEvent.click(screen.getByRole('button', { name: 'Star' }))
    await waitFor(() =>
      expect(mockStar).toHaveBeenCalledWith('act1', true),
    )
  })

  it('Archive calls emailAPI.archive(id) and navigates to /inbox', async () => {
    renderEmailPage()
    await waitForLoad()
    fireEvent.click(screen.getByRole('button', { name: /archive/i }))
    await waitFor(() =>
      expect(mockArchive).toHaveBeenCalledWith('act1'),
    )
    // onSuccess navigates to /inbox; sentinel confirms navigation
    await screen.findByText('inbox-sentinel')
  })

  it('Delete calls window.confirm and calls emailAPI.delete after confirmation', async () => {
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    renderEmailPage()
    await waitForLoad()
    fireEvent.click(screen.getByRole('button', { name: /delete/i }))
    expect(window.confirm).toHaveBeenCalledWith(
      'Are you sure you want to delete this email?',
    )
    await waitFor(() =>
      expect(mockDelete).toHaveBeenCalledWith('act1'),
    )
  })

  it('Delete does NOT call emailAPI.delete when confirm is cancelled', async () => {
    vi.spyOn(window, 'confirm').mockReturnValue(false)
    renderEmailPage()
    await waitForLoad()
    fireEvent.click(screen.getByRole('button', { name: /delete/i }))
    expect(window.confirm).toHaveBeenCalled()
    expect(mockDelete).not.toHaveBeenCalled()
  })
})
