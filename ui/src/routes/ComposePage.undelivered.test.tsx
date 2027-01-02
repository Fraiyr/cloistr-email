// @vitest-environment jsdom
/** What the sender sees when a message did not reach everybody, or nobody. */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { AxiosError, AxiosHeaders } from 'axios'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { claimDrafts } from '../lib/draft-autosave'

const send = vi.hoisted(() => vi.fn())
vi.mock('@cloistr/auth', async (orig) => ({ ...(await orig<typeof import('@cloistr/auth')>()), useNostrAuth: () => ({ signer: null }) }))
vi.mock('../lib/api', async (orig) => ({
  ...(await orig<typeof import('../lib/api')>()),
  emailAPI: { send, createDraft: async () => ({ data: { id: 'd1', updated_at: '' } }), deleteDraft: async () => ({ data: {} }) },
  keyAPI: { discover: async (email: string) => ({ data: { email, found: false } }) },
  encryptionAPI: { getCapabilities: async () => ({ data: { preferred_mode: 'none' } }) },
}))
import ComposePage from './ComposePage'
import UndeliveredNotice from '../components/UndeliveredNotice'

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
  claimDrafts('me')
  send.mockReset()
})
afterEach(cleanup)

async function write() {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={['/compose']}>
        <Routes>
          <Route path="/compose" element={<ComposePage />} />
          <Route path="/inbox" element={<><p>the inbox</p><UndeliveredNotice /></>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
  fireEvent.change(screen.getByPlaceholderText('recipient@example.com'), { target: { value: 'bob@a.test' } })
  fireEvent.change(screen.getByPlaceholderText('Email subject'), { target: { value: 'Hi' } })
  fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: 'Hello' } })
  const button = screen.getByRole('button', { name: /^send$/i }) as HTMLButtonElement
  await waitFor(() => expect(button.disabled).toBe(false)) // the encryption setting is in
  fireEvent.click(button)
}

describe('a message that did not arrive', () => {
  it('for some: counts as sent, and names who did not get it and why', async () => {
    send.mockResolvedValue({ data: { status: 'sent', recipient_results: [
      { email: 'bob@a.test', success: true, encrypted: false },
      { email: 'eve@b.test', success: false, encrypted: false, error: 'their mail server asked us to try again later' },
    ] } })
    await write()
    await screen.findByText('the inbox')
    const notice = screen.getByRole('alert')
    expect(notice.textContent).toContain('eve@b.test: their mail server asked us to try again later')
    expect(notice.textContent).not.toContain('bob@a.test')
    fireEvent.click(screen.getByText('Got it'))
    await waitFor(() => expect(screen.queryByRole('alert')).toBeNull())
  })

  it('perhaps: says that it may have arrived, and never offers to try again', async () => {
    const error = 'their mail server did not confirm it. It may have arrived. Ask before you send it again'
    send.mockResolvedValue({ data: { status: 'sent', recipient_results: [{ email: 'bob@a.test', success: false, unknown: true, encrypted: false, error }] } })
    await write()
    await screen.findByText('the inbox')
    const notice = screen.getByRole('alert').textContent
    expect(notice).toContain('could not confirm')
    expect(notice).toContain(`bob@a.test: ${error}`)
    expect(notice).not.toContain('did not reach')
    expect(notice).not.toContain('try them again')
  })

  it('not yet: says that Mail keeps trying, and never asks to send it again', async () => {
    send.mockResolvedValue({ data: { status: 'sent', recipient_results: [
      { email: 'bob@a.test', success: false, waiting: true, encrypted: false, error: 'their mail server asked us to try again later' },
    ] } })
    await write()
    await screen.findByText('the inbox')
    const notice = screen.getByRole('alert').textContent
    expect(notice).toContain('Not delivered yet:')
    expect(notice).toContain('bob@a.test')
    expect(notice).toContain('You do not need to send it again')
    expect(notice).not.toContain('did not reach')
    expect(notice).not.toContain('try them again')
  })

  it('for nobody: stays here with the text and the reason', async () => {
    const config = { headers: new AxiosHeaders() }
    const message = 'Your message was not sent. bob@a.test: their mail server asked us to try again later. Try again in about 15 minutes.'
    send.mockRejectedValue(new AxiosError('422', 'ERR', config, null, { status: 422, statusText: '', headers: {}, config, data: { code: 'DELIVERY_FAILED', message } }))
    await write()
    expect(await screen.findByText(message)).toBeTruthy()
    expect(screen.getByDisplayValue('Hello')).toBeTruthy()
  })

  it('with a file that Sent lacks: says so, and not that anybody missed the message', async () => {
    send.mockResolvedValue({ data: { status: 'sent', files_not_kept: 1, recipient_results: [{ email: 'bob@a.test', success: true, encrypted: false }] } })
    await write()
    await screen.findByText('the inbox')
    const notice = screen.getByRole('alert').textContent
    expect(notice).toContain('One file was sent with your message but could not be saved in Sent')
    expect(notice).not.toContain('did not reach')
  })

  it('with no copy in Sent: says so, and does not point there', async () => {
    send.mockResolvedValue({ data: { status: 'sent', sent_copy_missing: true, recipient_results: [
      { email: 'bob@a.test', success: true, encrypted: false },
      { email: 'eve@b.test', success: false, encrypted: false, error: 'no such address' },
    ] } })
    await write()
    await screen.findByText('the inbox')
    const notice = screen.getByRole('alert').textContent
    expect(notice).toContain('could not be saved in Sent')
    expect(notice).toContain('eve@b.test')
    expect(notice).not.toContain('It is in Sent')
  })

  it('for everybody it did: nothing extra is said', async () => {
    send.mockResolvedValue({ data: { status: 'sent', recipient_results: [{ email: 'bob@a.test', success: true, encrypted: false }] } })
    await write()
    await screen.findByText('the inbox')
    expect(screen.queryByRole('alert')).toBeNull()
  })
})
