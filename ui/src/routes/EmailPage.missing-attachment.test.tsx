// @vitest-environment jsdom
/**
 * An attachment whose content the server could not save is named and marked as
 * missing, with no download button that could only fail.
 */
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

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
      get: async (id: string) => ({
        data: {
          id,
          from: 'alice@example.org',
          to: ['me@cloistr.xyz'],
          subject: 'hello-markread',
          body: 'hi',
          is_encrypted: false,
          folder: 'INBOX',
          attachments: [
            { attachment_id: 'a1', filename: 'kept.pdf', content_type: 'application/pdf' },
            { attachment_id: 'a2', filename: 'lost.pdf', content_type: 'application/pdf', missing: true },
          ],
          created_at: '2026-10-29T10:00:00Z',
          read_at: '2026-10-29T10:05:00Z',
        },
      }),
    },
  }
})

afterEach(cleanup)

describe('EmailPage attachments', () => {
  it('names a missing attachment and offers download only for saved ones', async () => {
    const { default: EmailPage } = await import('./EmailPage')
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/emails/e1']}>
          <Routes>
            <Route path="/emails/:id" element={<EmailPage />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )
    await screen.findByText('lost.pdf')
    expect(screen.getAllByText(/could not be saved and is missing/)).toHaveLength(1)
    expect(screen.queryByRole('button', { name: 'Download lost.pdf' })).toBeNull()
    expect(screen.getByRole('button', { name: 'Download kept.pdf' })).toBeTruthy()
  })
})
