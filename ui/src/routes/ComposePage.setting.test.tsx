// @vitest-environment jsdom
/**
 * Nothing goes out while nobody has said how: the page starts at "no
 * encryption" before it knows the account's setting, and that is not a choice.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { claimDrafts, loadDraft } from '../lib/draft-autosave'

const send = vi.hoisted(() => vi.fn())
const setting = vi.hoisted(() => vi.fn())
const created = vi.hoisted(() => vi.fn(async (_req: unknown) => ({ data: { id: 'd1', updated_at: '' } })))
vi.mock('@cloistr/auth', async (orig) => ({
  ...(await orig<typeof import('@cloistr/auth')>()),
  useNostrAuth: () => ({ signer: { getPublicKey: async () => 'cd'.repeat(32), nip44Encrypt: async () => 'x', nip44Decrypt: async () => 'x' } }),
}))
vi.mock('../lib/api', async (orig) => ({
  ...(await orig<typeof import('../lib/api')>()),
  emailAPI: { send, createDraft: created, updateDraft: created, deleteDraft: async () => ({ data: {} }) },
  keyAPI: { discover: async (email: string) => ({ data: { email, found: true, pubkey: 'ab'.repeat(32) } }) },
  encryptionAPI: { getCapabilities: setting },
}))
import ComposePage from './ComposePage'

const WAIT = { timeout: 8000 }
const button = () => screen.getByRole('button', { name: /^send$/i }) as HTMLButtonElement
const radio = (mode: string) => document.querySelector(`input[type=radio][value=${mode}]`) as HTMLInputElement

function write(text = 'secret plan') {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={['/compose']}>
        <ComposePage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  if (!text) return
  fireEvent.change(screen.getByPlaceholderText('recipient@example.com'), { target: { value: 'bob@a.test' } })
  fireEvent.change(screen.getByPlaceholderText('Email subject'), { target: { value: 'Hi' } })
  fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: text } })
}

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
  claimDrafts('me')
  send.mockReset().mockResolvedValue({ data: { status: 'sent' } })
  setting.mockReset()
  created.mockClear()
})
afterEach(cleanup)

describe('sending before the encryption setting is known', () => {
  for (const [name, answer] of [
    ['fails', () => Promise.reject(new Error('503'))],
    ['is not an answer', () => Promise.resolve({ data: '<!doctype html>' })],
  ] as const) {
    it(`is not possible when it ${name}, until the sender chooses`, async () => {
      setting.mockImplementation(answer)
      write()
      await screen.findByText(/could not load your encryption setting/)
      expect(button().disabled).toBe(true)
      expect(radio('none').checked || radio('client').checked).toBe(false)
      fireEvent.click(button())
      expect(send).not.toHaveBeenCalled()

      fireEvent.click(radio('none'))
      expect(screen.queryByText(/could not load your encryption setting/)).toBeNull()
      fireEvent.click(button())
      await waitFor(() => expect(send).toHaveBeenCalledOnce())
      expect(send.mock.calls[0][0]).toMatchObject({ encryption_mode: 'none', body: 'secret plan' })
    })
  }

  it('can be asked for again, and then counts', async () => {
    setting.mockRejectedValueOnce(new Error('503')).mockResolvedValue({ data: { preferred_mode: 'client' } })
    write()
    fireEvent.click(await screen.findByRole('button', { name: 'Try again' }))
    await waitFor(() => expect(radio('client').checked).toBe(true))
    expect(screen.queryByText(/encryption setting/)).toBeNull()
  })

  it('is not possible while the answer is slow, and says so; the answer then counts', async () => {
    let arrive = (_: unknown) => {}
    setting.mockReturnValue(new Promise((done) => (arrive = done)))
    write()
    fireEvent.click(button())
    await screen.findByText(/still loading/, undefined, WAIT)
    expect(button().disabled).toBe(true)
    expect(send).not.toHaveBeenCalled()
    arrive({ data: { preferred_mode: 'client' } })
    await waitFor(() => expect(radio('client').checked).toBe(true))
    expect(screen.queryByText(/still loading/)).toBeNull()
  }, 15000)

  it('a late answer does not undo what the sender chose', async () => {
    let arrive = (_: unknown) => {}
    setting.mockReturnValue(new Promise((done) => (arrive = done)))
    write()
    await waitFor(() => expect(radio('client').disabled).toBe(false), WAIT)
    fireEvent.click(radio('client'))
    arrive({ data: { preferred_mode: 'none' } })
    await new Promise((r) => setTimeout(r, 100))
    expect(radio('client').checked).toBe(true)
  })

  it('a reload does not make a choice of it, and the text is not on disk', async () => {
    setting.mockReturnValue(new Promise(() => {}))
    write()
    await waitFor(() => expect(loadDraft('email_draft_compose')?.body).toBe('secret plan'), WAIT)
    expect(JSON.stringify({ ...localStorage })).not.toContain('secret plan')
    cleanup()
    write('')
    expect((screen.getByPlaceholderText('Write your message...') as HTMLTextAreaElement).value).toBe('secret plan')
    expect(button().disabled).toBe(true)
    cleanup()
    setting.mockResolvedValue({ data: { preferred_mode: 'client' } })
    write('')
    await waitFor(() => expect(radio('client').checked).toBe(true))
    expect(created.mock.calls.every(([r]) => !JSON.stringify(r).includes('secret plan'))).toBe(true)
  }, 20000)
})
