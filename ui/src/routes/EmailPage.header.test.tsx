// @vitest-environment jsdom
/**
 * EmailPage header / metadata tests:
 *   - From, To, Date fields rendered
 *   - Cc field rendered when the message has Cc recipients
 *   - Read timestamp rendered only when read_at is set
 *   - "Email not found" shown when emailAPI.get rejects
 */
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import EmailPage from './EmailPage'

// ── Hoisted spy ───────────────────────────────────────────────────────────────
const mockGet = vi.hoisted(() => vi.fn())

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
      get: mockGet,
    },
  }
})

afterEach(cleanup)

// ── Fixtures ──────────────────────────────────────────────────────────────────

const BASE_EMAIL = {
  id: 'hdr1',
  from: 'sender@example.com',
  to: ['recipient@cloistr.xyz'],
  cc: ['cc-person@example.com'],           // present in interface, see gap note below
  subject: 'Header test subject',
  body: 'Hello header test',
  is_encrypted: false,
  folder: 'INBOX',
  created_at: '2026-06-15T09:00:00Z',
  read_at: '2026-06-15T09:30:00Z',
}

function makeQC() {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } })
}

function renderEmailPage() {
  return render(
    <QueryClientProvider client={makeQC()}>
      <MemoryRouter initialEntries={['/emails/hdr1']}>
        <Routes>
          <Route path="/emails/:id" element={<EmailPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

// ── Tests ─────────────────────────────────────────────────────────────────────

describe('EmailPage header metadata', () => {
  it('shows the From field with the sender address', async () => {
    mockGet.mockResolvedValue({ data: BASE_EMAIL })
    renderEmailPage()
    await screen.findByText('sender@example.com')
    expect(screen.queryByText('From:')).toBeTruthy()
  })

  it('shows the To field with the recipient address', async () => {
    mockGet.mockResolvedValue({ data: BASE_EMAIL })
    renderEmailPage()
    await screen.findByText('recipient@cloistr.xyz')
    expect(screen.queryByText('To:')).toBeTruthy()
  })

  it('shows Cc recipients when cc is set', async () => {
    mockGet.mockResolvedValue({ data: BASE_EMAIL })
    renderEmailPage()
    await screen.findByText('sender@example.com') // wait for load
    expect(screen.getByText(/Cc:/)).toBeTruthy()
    expect(screen.getByText(/cc-person@example.com/)).toBeTruthy()
  })

  it('shows no Cc line when there are no Cc recipients', async () => {
    mockGet.mockResolvedValue({ data: { ...BASE_EMAIL, cc: [] } })
    renderEmailPage()
    await screen.findByText('sender@example.com')
    expect(screen.queryByText(/Cc:/)).toBeNull()
  })

  it('shows the Date field', async () => {
    mockGet.mockResolvedValue({ data: BASE_EMAIL })
    renderEmailPage()
    await screen.findByText('sender@example.com')
    expect(screen.queryByText('Date:')).toBeTruthy()
  })

  it('shows the Read timestamp when read_at is set', async () => {
    mockGet.mockResolvedValue({ data: BASE_EMAIL })
    renderEmailPage()
    await screen.findByText('sender@example.com')
    expect(screen.queryByText('Read:')).toBeTruthy()
  })

  it('does not show Read when read_at is absent', async () => {
    const unread = { ...BASE_EMAIL, read_at: undefined }
    mockGet.mockResolvedValue({ data: unread })
    renderEmailPage()
    await screen.findByText('sender@example.com')
    expect(screen.queryByText('Read:')).toBeNull()
  })

  it('shows "Email not found" when emailAPI.get rejects', async () => {
    mockGet.mockRejectedValue(new Error('404 not found'))
    renderEmailPage()
    await screen.findByText('Email not found')
  })
})
