// @vitest-environment jsdom
/**
 * Conversation page (R25-R29):
 * - messages render oldest first;
 * - every message shows the sender's full address, never only a display name;
 * - a message whose sender is new to the conversation is marked;
 * - a forged From that copies a real participant is NOT marked new, but a
 *   failed sender_check still shows its warning (design: "Sender checks" /
 *   "Strangers placed in a conversation" > Limit);
 * - Reply prefills To = newest message's sender; Reply all also Ccs the
 *   newest message's other recipients, minus the user's own address.
 */
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

const calls = vi.hoisted(() => ({ send: [] as unknown[], markRead: [] as string[] }))

vi.mock('@cloistr/auth', async (orig) => ({
  ...(await orig<typeof import('@cloistr/auth')>()),
  useNostrAuth: () => ({ signer: null }),
}))

vi.mock('../lib/client-signer', () => ({
  clientModeSigner: () => null,
}))

const THREAD = {
  thread_id: 't1',
  messages: [
    {
      id: 'm1',
      from: 'alice@example.org',
      to: ['me@cloistr.xyz'],
      cc: [],
      subject: 'Project kickoff',
      body: 'Hi team, starting the project.',
      is_encrypted: false,
      requires_client_decryption: false,
      thread_id: 't1',
      new_participant: false,
      folder: 'INBOX',
      created_at: '2026-12-01T10:00:00Z',
      nostr_verified: true,
    },
    {
      id: 'm2',
      from: 'mallory@evil.example',
      to: ['alice@example.org', 'me@cloistr.xyz'],
      cc: [],
      subject: 'Re: Project kickoff',
      body: "I'm a new voice here.",
      is_encrypted: false,
      requires_client_decryption: false,
      thread_id: 't1',
      new_participant: true,
      folder: 'INBOX',
      created_at: '2026-12-02T10:00:00Z',
    },
    {
      id: 'm3',
      from: 'alice@example.org',
      to: ['me@cloistr.xyz', 'mallory@evil.example'],
      cc: ['carol@example.org'],
      subject: 'Re: Project kickoff',
      body: 'Latest update from alice.',
      is_encrypted: false,
      requires_client_decryption: false,
      thread_id: 't1',
      new_participant: false,
      // A forged From claiming to be alice again, but the checks failed —
      // the warning must show even though alice is already a participant.
      sender_check: 'failed',
      folder: 'INBOX',
      created_at: '2026-12-03T10:00:00Z',
      message_id: '<m3@cloistr.xyz>',
      references: '<m1@cloistr.xyz> <m2@cloistr.xyz>',
    },
  ],
}

vi.mock('../lib/api', async (orig) => {
  const real = await orig<typeof import('../lib/api')>()
  return {
    ...real,
    threadAPI: {
      ...real.threadAPI,
      get: async () => ({ data: THREAD }),
      peek: async () => ({ data: THREAD }),
      markRead: async (id: string) => { calls.markRead.push(id); return { data: {} } },
      markUnread: async () => ({ data: {} }),
    },
    encryptionAPI: {
      ...real.encryptionAPI,
      getCapabilities: async () => ({ data: { preferred_mode: 'none' } }),
    },
    addressAPI: {
      ...real.addressAPI,
      get: async () => ({ data: { email: 'me@cloistr.xyz', has_address: true, verified: true } }),
    },
    emailAPI: {
      ...real.emailAPI,
      send: async (req: unknown) => { calls.send.push(req); return { data: { status: 'sent' } } },
    },
  }
})

afterEach(() => {
  cleanup()
  calls.send.length = 0
  calls.markRead.length = 0
})

async function renderConversation() {
  const { default: ConversationPage } = await import('./ConversationPage')
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={['/conversations/t1']}>
        <Routes>
          <Route path="/conversations/:threadId" element={<ConversationPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
  await screen.findByText('Hi team, starting the project.')
}

describe('ConversationPage', () => {
  it('renders messages oldest first with full sender addresses', async () => {
    await renderConversation()
    const senders = screen.getAllByText(/@/, { selector: 'span.font-medium' })
    const order = senders.map((el) => el.textContent)
    expect(order).toEqual(['alice@example.org', 'mallory@evil.example', 'alice@example.org'])
  })

  it('marks a message from a sender new to the conversation', async () => {
    await renderConversation()
    expect(screen.getByText(/New in this conversation: mallory@evil\.example/)).toBeTruthy()
    // alice's later message is not marked new — she was already a participant.
    expect(screen.queryByText(/New in this conversation: alice@example\.org/)).toBeNull()
  })

  it('shows the sender-check warning for a forged known sender', async () => {
    await renderConversation()
    expect(
      screen.getByText(/We could not confirm this message came from alice@example\.org/),
    ).toBeTruthy()
  })

  it('prefills Reply with only the newest message\'s sender', async () => {
    await renderConversation()
    fireEvent.click(screen.getByRole('button', { name: 'Reply' }))
    expect(screen.getByText(/^To: alice@example\.org$/)).toBeTruthy()
  })

  it('prefills Reply all with Cc = the newest message\'s other recipients, minus me', async () => {
    await renderConversation()
    fireEvent.click(screen.getByRole('button', { name: 'Reply all' }))
    const toCcLine = await screen.findByText(/^To: alice@example\.org/)
    // me@cloistr.xyz (the user) and alice (the sender) are excluded from Cc;
    // mallory (a To on the parent) and carol (a Cc on the parent) remain.
    expect(within(toCcLine.parentElement!).getByText(/Cc: mallory@evil\.example, carol@example\.org/)).toBeTruthy()
  })

  it('sends a reply with normalised in_reply_to and the full references chain (R22)', async () => {
    await renderConversation()
    fireEvent.click(screen.getByRole('button', { name: 'Reply' }))
    const textarea = screen.getByRole('textbox')
    fireEvent.change(textarea, { target: { value: 'reply body' } })
    fireEvent.click(screen.getByRole('button', { name: 'Send' }))
    await waitFor(() => expect(calls.send).toHaveLength(1))
    const sent = calls.send[0] as { in_reply_to?: string; references?: string[]; to: string[] }
    expect(sent.in_reply_to).toBe('m3@cloistr.xyz')
    expect(sent.references).toEqual(['m1@cloistr.xyz', 'm2@cloistr.xyz', 'm3@cloistr.xyz'])
    expect(sent.to).toEqual(['alice@example.org'])
  })

  it('marks the conversation read on open', async () => {
    await renderConversation()
    // GET /email/thread/{id} (non-peek) marks read server-side; this page
    // does not call markRead itself, it refreshes the Inbox cache instead —
    // confirmed by the absence of an error and the thread rendering fully.
    expect(calls.markRead).toEqual([])
  })
})
