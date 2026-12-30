// @vitest-environment jsdom
/**
 * From the conversation into Compose, both real pages: who a reply goes to,
 * how a reply to encrypted mail starts, and what each message offers (R25-R29).
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { claimDrafts } from '../lib/draft-autosave'
import { wrapProtectedHeaders } from '../lib/protected-headers'
import type { SendEmailRequest, ThreadMessage } from '../lib/api'

const ME = 'me@cloistr.xyz'
const state = vi.hoisted(() => ({
  messages: [] as Record<string, unknown>[],
  gets: 0,
  peeks: 0,
  failArchive: false,
  arrives: null as Record<string, unknown> | null,
  deleted: [] as string[][],
  sent: [] as unknown[],
}))

const signer = {
  getPublicKey: async () => 'a'.repeat(64),
  nip44Encrypt: async () => 'x',
  nip44Decrypt: async () => 'x',
  signEvent: async (e: unknown) => e,
}
vi.mock('@cloistr/auth', async (orig) => ({
  ...(await orig<typeof import('@cloistr/auth')>()),
  useNostrAuth: () => ({ signer }),
}))
vi.mock('../lib/body-crypto', async (orig) => ({
  ...(await orig<typeof import('../lib/body-crypto')>()),
  openClientBody: async () => wrapProtectedHeaders('Salary review', 'the number is 90'),
}))
vi.mock('../lib/api', async (orig) => {
  const real = await orig<typeof import('../lib/api')>()
  const now = '2026-12-29T12:00:00Z'
  return {
    ...real,
    threadAPI: {
      ...real.threadAPI,
      // As the server: opening marks received mail read, peeking does not.
      get: async () => {
        state.gets++
        state.messages = state.messages.map((m) => (m.direction === 'sent' ? m : { ...m, read_at: m.read_at ?? now }))
        return { data: { thread_id: 't1', messages: state.messages, own_addresses: ['alias@cloistr.xyz'] } }
      },
      peek: async () => {
        state.peeks++
        return { data: { thread_id: 't1', messages: state.messages } }
      },
      markUnread: async () => {
        state.messages = state.messages.map((m) => ({ ...m, read_at: undefined }))
        return { data: {} }
      },
      // As the server: only the named messages go, and never a draft.
      delete: async (_id: string, ids: string[]) => {
        state.deleted.push(ids)
        if (state.arrives) state.messages = [...state.messages, state.arrives]
        state.messages = state.messages.filter((m) => m.direction === 'draft' || !ids.includes(m.id as string))
        return { data: { remaining: state.messages.filter((m) => m.direction !== 'draft').length } }
      },
      archive: async () => {
        if (state.failArchive) throw new Error('500')
        return { data: {} }
      },
    },
    emailAPI: {
      ...real.emailAPI,
      get: async (id: string) => ({ data: { ...state.messages.find((m) => m.id === id), own_addresses: ['Me@Cloistr.xyz', 'alias@cloistr.xyz'] } }),
      send: async (req: SendEmailRequest) => {
        state.sent.push(req)
        return { data: { status: 'pending' } }
      },
      createDraft: async () => ({ data: { id: 'd' } }),
      updateDraft: async () => ({ data: {} }),
    },
    encryptionAPI: { ...real.encryptionAPI, getCapabilities: async () => ({ data: { preferred_mode: 'none' } }) },
    keyAPI: { ...real.keyAPI, discover: async (email: string) => ({ data: { email, found: true, pubkey: 'b'.repeat(64) } }) },
  }
})

let n = 0
const msg = (m: Partial<ThreadMessage>): Record<string, unknown> => ({
  id: `c${++n}`, from: 'alice@example.org', to: [ME], cc: [], subject: 'Plan', body: 'hello', is_encrypted: false,
  requires_client_decryption: false, thread_id: 't1', new_participant: false, folder: 'INBOX', direction: 'received',
  created_at: `2026-12-0${n % 9 + 1}T10:00:00Z`, message_id: `<m${n}@x>`, ...m,
})
const ENVELOPE = '{"v":1,"type":"body","ciphertext":"QUJD"}'
const encrypted = (m: Partial<ThreadMessage> = {}) =>
  msg({ subject: 'Encrypted message', body: '', encrypted_body: ENVELOPE, is_encrypted: true, requires_client_decryption: true, sender_pubkey: 'c'.repeat(64), ...m })

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
  claimDrafts('me')
  Object.assign(state, { gets: 0, peeks: 0, failArchive: false, arrives: null, deleted: [], sent: [] })
})
afterEach(cleanup)

async function show(messages: Record<string, unknown>[]) {
  state.messages = messages
  const [{ default: ConversationPage }, { default: ComposePage }] = await Promise.all([import('./ConversationPage'), import('./ComposePage')])
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={['/conversations/t1']}>
        <Routes>
          <Route path="/conversations/:threadId" element={<ConversationPage />} />
          <Route path="/compose" element={<ComposePage />} />
          <Route path="/inbox" element={<p>the inbox</p>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
  await screen.findByRole('button', { name: /^Reply to / })
}
const press = (name: string | RegExp) => fireEvent.click(screen.getByRole('button', { name }))
const box = (ph: string) => screen.getByPlaceholderText(ph) as HTMLInputElement
const to = () => box('recipient@example.com').value
const cc = () => (screen.queryByPlaceholderText('email1@example.com, email2@example.com') as HTMLInputElement | null)?.value ?? ''
const composed = () => waitFor(() => expect(box('Email subject').value).not.toBe(''), { timeout: 3000 })
const radio = (mode: string) => document.querySelector(`input[type=radio][value=${mode}]`) as HTMLInputElement

describe('who a reply goes to', () => {
  it('the newest message somebody else sent, not the user, when the user wrote last', async () => {
    await show([msg({ from: 'alice@example.org', body: 'question' }), msg({ from: ME, to: ['alice@example.org'], direction: 'sent', body: 'my own answer' })])
    press(/^Reply to /)
    await composed()
    expect(to()).toBe('alice@example.org')
    expect(box('Write your message...').value).toContain('> question')
    expect(box('Write your message...').value).not.toContain('my own answer')
  })

  it('never a draft, and the button names who gets it', async () => {
    await show([msg({ from: 'alice@example.org', body: 'question' }), msg({ from: ME, to: ['alice@example.org'], direction: 'draft', body: 'half written' })])
    press('Reply to alice@example.org')
    await composed()
    expect(to()).toBe('alice@example.org')
    expect(box('Write your message...').value).not.toContain('half written')
  })

  it('never names one of the user\'s own addresses', async () => {
    await show([msg({ from: ME, to: ['alias@cloistr.xyz', 'bob@example.org'], direction: 'sent' })])
    press('Reply to bob@example.org')
    await composed()
    expect(to()).toBe('bob@example.org')
  })

  it('a newcomer is marked beside the button that would answer them', async () => {
    await show([msg({ from: 'alice@example.org' }), msg({ from: 'eve@evil.example', new_participant: true })])
    const button = screen.getByRole('button', { name: 'Reply to eve@evil.example' })
    expect(button.parentElement?.textContent).toContain('New in this conversation')
  })

  it('no mark when the one answered is known', async () => {
    await show([msg({ from: 'eve@evil.example', new_participant: true }), msg({ from: 'alice@example.org' })])
    const button = screen.getByRole('button', { name: 'Reply to alice@example.org' })
    expect(button.parentElement?.textContent).not.toContain('New in this conversation')
  })

  it('the original recipients when nobody has answered yet', async () => {
    await show([msg({ from: ME, to: ['bob@example.org'], cc: ['carol@example.org'], direction: 'sent' })])
    press('Reply all')
    await composed()
    expect([to(), cc()]).toEqual(['bob@example.org', 'carol@example.org'])
  })

  it('reply all: sender in To, everyone else in Cc, never the user or anybody twice', async () => {
    await show([msg({ to: ['ME@cloistr.xyz', '"Doe, Jane" <jane@example.org>'], cc: ['alias@cloistr.xyz', 'Jane@Example.org', 'carol@example.org', 'alice@example.org'] })])
    press('Reply all')
    await composed()
    expect([to(), cc()]).toEqual(['alice@example.org', 'jane@example.org, carol@example.org'])
  })

  it('keeps the thread: bare ids, and the whole chain of references', async () => {
    await show([msg({ message_id: '<m3@x>', references: '<m1@x> <m2@x>' })])
    press(/^Reply to /)
    await composed()
    fireEvent.click(screen.getByText('Send'))
    await waitFor(() => expect(state.sent).toHaveLength(1), { timeout: 3000 })
    expect(state.sent[0]).toMatchObject({ in_reply_to: 'm3@x', references: ['m1@x', 'm2@x', 'm3@x'], to: ['alice@example.org'] })
  })
})

describe('encrypted messages in a conversation', () => {
  it('say so, never show the ciphertext, and open with the user\'s key', async () => {
    await show([msg({ body: 'plain one' }), encrypted()])
    expect(document.body.textContent).not.toContain('ciphertext')
    expect(screen.getByText('This message is encrypted.')).toBeTruthy()
    press('Decrypt message')
    await screen.findByText(/the number is 90/)
    expect(screen.getAllByText('Salary review').length).toBeGreaterThan(0)
  })

  it.each([['Reply', /^Reply to /], ['Reply all', /^Reply all$/], ['Forward', /^Forward message from alice/]])(
    '%s starts encrypted, and plain needs the confirm',
    async (_name, button) => {
      await show([encrypted()])
      press(button)
      await waitFor(() => expect(radio('client').checked).toBe(true), { timeout: 3000 })
      await composed()
      fireEvent.change(box('recipient@example.com'), { target: { value: 'bob@example.org' } })
      fireEvent.change(box('Write your message...'), { target: { value: 'typed' } })
      fireEvent.click(radio('none'))
      const send = screen.getByText('Send') as HTMLButtonElement
      expect(send.disabled).toBe(true)
      fireEvent.click(send)
      expect(state.sent).toHaveLength(0)
      expect(screen.getByRole('button', { name: 'Send without encryption anyway' })).toBeTruthy()
    },
  )
})

describe('the conversation itself', () => {
  it('stays unread after "Mark unread"', async () => {
    await show([msg({}), msg({ from: ME, direction: 'sent' })])
    // Opening marked the received one read; the user's own never counts.
    press('Mark unread')
    await screen.findByRole('button', { name: 'Mark read' })
    await waitFor(() => expect(state.peeks).toBeGreaterThan(0))
    expect(state.gets).toBe(1)
    expect(state.messages[0].read_at).toBeUndefined()
  })

  it('offers each message\'s files, formatted version and forward', async () => {
    await show([
      msg({ attachments: [{ attachment_id: 'a1', filename: 'first.pdf' }], html_body: '<p>one</p>' }),
      msg({ from: 'bob@example.org', attachments: [{ attachment_id: 'a2', filename: 'second.pdf' }], html_body: '<p>two</p>' }),
    ])
    press('Expand all')
    expect(screen.getByRole('button', { name: 'Download first.pdf' })).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Download second.pdf' })).toBeTruthy()
    expect(document.querySelectorAll('iframe')).toHaveLength(0)
    const folds = [...document.querySelectorAll('details')]
    expect(folds).toHaveLength(2)
    for (const d of folds) {
      d.open = true
      fireEvent(d, new Event('toggle'))
    }
    const frames = [...document.querySelectorAll('iframe')]
    expect(frames.map((f) => f.getAttribute('srcdoc'))).toEqual(['<p>one</p>', '<p>two</p>'])
    for (const f of frames) expect(f.getAttribute('sandbox')).toBe('')
    press('Forward message from alice@example.org')
    await waitFor(() => expect(box('Write your message...').value).toContain('hello'), { timeout: 3000 })
    expect(box('Email subject').value).toBe('Fwd: Plan')
  })

  it('does not question the user\'s own messages', async () => {
    await show([msg({ from: ME, direction: 'sent' })])
    expect(screen.queryByText('Sender not verified')).toBeNull()
  })

  it('asks before deleting, naming how many messages and whose', async () => {
    const ask = vi.spyOn(window, 'confirm').mockReturnValue(false)
    await show([msg({}), msg({ from: 'Alice@example.org' }), msg({ from: 'eve@evil.example' }), msg({ from: ME, direction: 'draft' })])
    press('Delete')
    expect(ask).toHaveBeenCalledWith(
      'Delete 3 messages from 2 people (Alice@example.org, eve@evil.example)? Your unfinished draft is kept.',
    )
    ask.mockRestore()
  })

  it('deletes the messages shown, and shows one that arrived meanwhile', async () => {
    const ask = vi.spyOn(window, 'confirm').mockReturnValue(true)
    const shown = [msg({}), msg({ from: ME, direction: 'draft' })]
    state.arrives = msg({ from: 'eve@evil.example', body: 'just arrived' })
    await show(shown)
    press('Delete')
    expect(await screen.findByText(/new message arrived.*not deleted/)).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Undo' })).toBeTruthy()
    expect(state.deleted).toEqual([[shown[0].id]])
    expect(await screen.findByText('just arrived')).toBeTruthy()
    expect(screen.queryByText('the inbox')).toBeNull()

    state.arrives = null
    press('Delete')
    await waitFor(() => expect(state.deleted).toHaveLength(2))
    await waitFor(() => expect(screen.queryByText(/new message arrived/)).toBeNull())
    ask.mockRestore()
  })

  it('a conversation that is only a draft can be deleted', async () => {
    const ask = vi.spyOn(window, 'confirm').mockReturnValue(true)
    const draft = msg({ from: ME, to: ['bob@example.org'], direction: 'draft' })
    await show([draft])
    press('Delete')
    expect(ask).toHaveBeenCalledWith('Delete this unfinished draft? This cannot be undone.')
    await waitFor(() => expect(state.deleted).toEqual([[draft.id]]))
    await screen.findByText('the inbox')
    ask.mockRestore()
  })

  it('names the action that failed', async () => {
    state.failArchive = true
    await show([msg({})])
    press('Archive')
    expect((await screen.findByRole('alert')).textContent).toContain('Could not archive the conversation.')
  })
})
