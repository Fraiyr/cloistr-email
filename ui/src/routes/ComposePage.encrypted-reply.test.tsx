// @vitest-environment jsdom
/**
 * A reply to, or forward of, an encrypted message starts encrypted whatever
 * the user's default ('none' for every account that never set one), and
 * going plain needs an explicit confirm after a warning. Before this, the
 * reply started in the default mode and carried the decrypted protected
 * subject, so with 'none' it went out readable.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { nip44, nip04, generateSecretKey, getPublicKey, finalizeEvent } from 'nostr-tools'
import type { SignerInterface } from '@cloistr/auth'
import type { SendEmailRequest } from '../lib/api'
import { cacheProtectedSubject, wrapProtectedHeaders } from '../lib/protected-headers'
import { claimDrafts } from '../lib/draft-autosave'
import { AxiosError, AxiosHeaders } from 'axios'
// The server's real answer for a received encrypted message, recorded and
// checked by internal/api/received_encrypted_contract_test.go.
import received from './__fixtures__/received-encrypted.json'

function keySigner() {
  const sk = generateSecretKey()
  const pk = getPublicKey(sk)
  const signer = {
    getPublicKey: async () => pk,
    signEvent: async (ev: Parameters<typeof finalizeEvent>[0]) => finalizeEvent(ev, sk),
    encrypt: async (peer: string, pt: string) => nip04.encrypt(sk, peer, pt),
    decrypt: async (peer: string, ct: string) => nip04.decrypt(sk, peer, ct),
    nip44Encrypt: async (peer: string, pt: string) => nip44.encrypt(pt, nip44.getConversationKey(sk, peer)),
    nip44Decrypt: async (peer: string, ct: string) => nip44.decrypt(ct, nip44.getConversationKey(sk, peer)),
  } as unknown as SignerInterface
  return { signer, pk }
}

const me = keySigner()
const bob = keySigner()

const sent: SendEmailRequest[] = []
const draftModes: string[] = []
let originals: Record<string, unknown> = {}
let failGet = false
let failOpen = false
let openCalls = 0
let holdOpen: Promise<void> | null = null
let refuseEncrypted = false

vi.mock('@cloistr/auth', async (orig) => ({
  ...(await orig<typeof import('@cloistr/auth')>()),
  useNostrAuth: () => ({ signer: me.signer }),
}))
vi.mock('../lib/email-compose', async (orig) => ({
  ...(await orig<typeof import('../lib/email-compose')>()),
  // libsodium rejects jsdom's typed arrays; record the call instead.
  buildClientModeSend: async (_msg: unknown, recipients: Record<string, string>) => ({
    subject: 'Encrypted message',
    body: undefined,
    pre_encrypted_body: '{}',
    recipient_pubkeys: recipients,
  }),
}))
vi.mock('../lib/body-crypto', async (orig) => ({
  ...(await orig<typeof import('../lib/body-crypto')>()),
  openClientBody: async () => {
    openCalls++
    if (holdOpen) await holdOpen
    if (failOpen) throw new Error('refused')
    return wrapProtectedHeaders('Salary review', 'the number is 90')
  },
}))
vi.mock('../lib/server-draft', async (orig) => ({
  ...(await orig<typeof import('../lib/server-draft')>()),
  buildServerDraft: async (fields: { encryptionMode: string; subject: string; body: string }) => {
    draftModes.push(fields.encryptionMode)
    return { to: 'bob@cloistr.xyz', subject: fields.subject, body: fields.body, encryption_mode: fields.encryptionMode }
  },
  openServerDraft: async () => ({
    to: 'bob@cloistr.xyz',
    cc: '',
    subject: 'Re: Salary review',
    body: 'reply text',
    encryptionMode: 'client',
  }),
}))
vi.mock('../lib/api', async (orig) => ({
  ...(await orig<typeof import('../lib/api')>()),
  emailAPI: {
    get: async (id: string) => {
      if (failGet) throw new Error('network down')
      return { data: originals[id] ?? null }
    },
    getAttachment: async (_id: string, attachmentId: string) => {
      if (attachmentId === 'broken') throw new Error('gone')
      return { data: { attachment_id: attachmentId, filename: 'x', content_type: 'application/pdf', data_base64: btoa('pdf') } }
    },
    send: async (req: SendEmailRequest) => {
      sent.push(req)
      if (refuseEncrypted && req.encryption_mode !== 'none') {
        const config = { headers: new AxiosHeaders() }
        throw new AxiosError('Request failed with status code 400', 'ERR_BAD_REQUEST', config, null, {
          status: 400, statusText: 'Bad Request', headers: {}, config,
          data: { code: 'SERVER_ENCRYPTION_FAILED', message: 'encryption failed, so the message was NOT sent' },
        })
      }
      return { data: { status: 'pending' } }
    },
    createDraft: async () => ({ data: { id: 'd-new' } }),
    updateDraft: async () => ({ data: {} }),
    delete: async () => ({ data: {} }),
  },
  encryptionAPI: {
    getCapabilities: async () => ({ data: { preferred_mode: 'none', has_nip46: false } }),
  },
  keyAPI: {
    discover: async (email: string) => ({
      data: email === 'bob@cloistr.xyz' ? { email, found: true, pubkey: bob.pk } : { email, found: false },
    }),
  },
}))

const encryptedOriginal = {
  id: 'orig-enc',
  from: 'bob@cloistr.xyz',
  to: ['me@cloistr.xyz'],
  subject: 'Encrypted message',
  body: '',
  encrypted_body: '{"v":1}',
  is_encrypted: true,
  requires_client_decryption: true,
  sender_pubkey: bob.pk,
  message_id: 'm1@cloistr.xyz',
  created_at: '2026-12-29T10:00:00Z',
  folder: 'INBOX',
}
const plainOriginal = {
  ...encryptedOriginal,
  id: 'orig-plain',
  subject: 'Lunch',
  body: 'noon?',
  encrypted_body: undefined,
  is_encrypted: false,
  requires_client_decryption: false,
}

beforeEach(() => {
  sent.length = 0
  draftModes.length = 0
  localStorage.clear()
  sessionStorage.clear()
  // Layout claims the drafts for the signed-in account; this page test has no Layout.
  claimDrafts('me')
  originals = { 'orig-enc': encryptedOriginal, 'orig-plain': plainOriginal, [received.id]: received, 'd1': { id: 'd1' } }
  failGet = false
  failOpen = false
  openCalls = 0
  refuseEncrypted = false
  // The user opened and decrypted the original: its protected subject is cached.
  cacheProtectedSubject('orig-enc', 'Salary review')
})
afterEach(cleanup)

async function open(path: string) {
  const { default: ComposePage } = await import('./ComposePage')
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter initialEntries={[path]}>
        <ComposePage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const radio = (mode: string) => document.querySelector(`input[type=radio][value=${mode}]`) as HTMLInputElement

describe('reply to encrypted mail', () => {
  it('starts encrypted although the default is none, and sends encrypted', async () => {
    await open('/compose?reply=orig-enc')
    await waitFor(() => expect(screen.getByPlaceholderText('Email subject')).toHaveProperty('value', 'Re: Salary review'))
    await waitFor(() => expect(radio('client').checked).toBe(true), { timeout: 3000 })
    await waitFor(() => expect(radio('client').disabled).toBe(false), { timeout: 3000 })
    fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: 'my answer' } })
    fireEvent.click(screen.getByText('Send'))
    await waitFor(() => expect(sent).toHaveLength(1), { timeout: 3000 })
    expect(sent[0].encryption_mode).toBe('client')
    expect(sent[0].subject).not.toContain('Salary review')
  })

  it('going plain warns, blocks Send until confirmed, then sends plain', async () => {
    await open('/compose?reply=orig-enc')
    await waitFor(() => expect(radio('client').checked).toBe(true), { timeout: 3000 })
    fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: 'my answer' } })
    fireEvent.click(radio('none'))
    expect(screen.getByRole('alert').textContent).toMatch(/replying to an encrypted message/)
    const send = screen.getByText('Send') as HTMLButtonElement
    expect(send.disabled).toBe(true)
    fireEvent.click(send)
    expect(sent).toHaveLength(0)

    fireEvent.click(screen.getByRole('button', { name: 'Send without encryption anyway' }))
    expect(send.disabled).toBe(false)
    fireEvent.click(send)
    await waitFor(() => expect(sent).toHaveLength(1), { timeout: 3000 })
    expect(sent[0].encryption_mode).toBe('none')
  })

  it('forward of encrypted mail starts encrypted too', async () => {
    await open('/compose?forward=orig-enc')
    await waitFor(() => expect(radio('client').checked).toBe(true), { timeout: 3000 })
    fireEvent.click(radio('none'))
    expect(screen.getByRole('alert').textContent).toMatch(/forwarding an encrypted message/)
  })

  it.each(['reply', 'forward'])('%s to mail as the server really returns it: encrypted, plain only after the confirm', async (action) => {
    await open(`/compose?${action}=${received.id}`)
    await waitFor(() => expect(radio('client').checked).toBe(true), { timeout: 3000 })
    fireEvent.change(screen.getByPlaceholderText('recipient@example.com'), { target: { value: 'bob@cloistr.xyz' } })
    fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: 'typed text' } })
    fireEvent.click(radio('none'))
    const send = screen.getByText('Send') as HTMLButtonElement
    expect(send.disabled).toBe(true)
    fireEvent.click(send)
    expect(sent).toHaveLength(0)
    fireEvent.click(screen.getByRole('button', { name: 'Send without encryption anyway' }))
    fireEvent.click(send)
    await waitFor(() => expect(sent).toHaveLength(1), { timeout: 3000 })
    expect(sent[0].encryption_mode).toBe('none')
  })

  it('reply to plain mail keeps the default and shows no warning', async () => {
    await open('/compose?reply=orig-plain')
    await waitFor(() => expect(screen.getByPlaceholderText('Email subject')).toHaveProperty('value', 'Re: Lunch'))
    expect(radio('none').checked).toBe(true)
    expect(screen.queryByRole('alert')).toBeNull()
  })
})

describe('saved draft of such a reply', () => {
  it('reopens encrypted, and is never saved to the server in plain before the confirm', async () => {
    await open('/compose?draft=d1')
    await waitFor(() => expect(radio('client').checked).toBe(true), { timeout: 3000 })
    fireEvent.click(radio('none'))
    expect(screen.getByRole('alert').textContent).toMatch(/draft was saved encrypted/)
    fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: 'edited' } })
    // The server save runs 3 s after typing stops.
    await new Promise((r) => setTimeout(r, 3600))
    expect(draftModes).not.toContain('none')

    fireEvent.click(screen.getByRole('button', { name: 'Send without encryption anyway' }))
    fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: 'edited again' } })
    await waitFor(() => expect(draftModes).toContain('none'), { timeout: 5000 })
  }, 15000)
})

describe('wider rules', () => {
  it('original not loaded: a restored plain reply cannot be sent or saved without the confirm', async () => {
    failGet = true
    localStorage.setItem(
      'email_draft_reply_orig-enc@me',
      JSON.stringify({ v: 1, draft: { to: 'bob@cloistr.xyz', cc: '', subject: 'Re: Salary review', body: 'old', encryptionMode: 'none', showCc: false, savedAt: 1 } }),
    )
    await open('/compose?reply=orig-enc')
    await waitFor(() => expect(screen.getByPlaceholderText('Email subject')).toHaveProperty('value', 'Re: Salary review'))
    expect(screen.getByRole('alert').textContent).toMatch(/has not loaded/)
    const send = screen.getByText('Send') as HTMLButtonElement
    expect(send.disabled).toBe(true)
    fireEvent.click(send)
    expect(sent).toHaveLength(0)
  })

  it('server mode on a reply to encrypted mail warns that the subject is readable', async () => {
    await open('/compose?reply=orig-enc')
    await waitFor(() => expect(radio('client').checked).toBe(true), { timeout: 3000 })
    await waitFor(() => expect(radio('server').disabled).toBe(false), { timeout: 3000 })
    fireEvent.click(radio('server'))
    expect(radio('server').checked).toBe(true)
    expect(screen.getByRole('alert').textContent).toMatch(/not the subject/)
    expect((screen.getByText('Send') as HTMLButtonElement).disabled).toBe(true)
    expect(screen.getByRole('button', { name: 'Send with a readable subject anyway' })).toBeTruthy()
  })

  it('a confirm is asked again after any change of mode', async () => {
    await open('/compose?reply=orig-enc')
    await waitFor(() => expect(radio('client').checked).toBe(true), { timeout: 3000 })
    fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: 'x' } })
    fireEvent.click(radio('none'))
    fireEvent.click(screen.getByRole('button', { name: 'Send without encryption anyway' }))
    expect((screen.getByText('Send') as HTMLButtonElement).disabled).toBe(false)
    await waitFor(() => expect(radio('client').disabled).toBe(false), { timeout: 3000 })
    fireEvent.click(radio('client'))
    expect(radio('client').checked).toBe(true)
    fireEvent.click(radio('none'))
    expect((screen.getByText('Send') as HTMLButtonElement).disabled).toBe(true)
    expect(screen.getByRole('button', { name: 'Send without encryption anyway' })).toBeTruthy()
  })

  it('a reply to encrypted mail is autosaved only to sessionStorage', async () => {
    await open('/compose?reply=orig-enc')
    await waitFor(() => expect(radio('client').checked).toBe(true), { timeout: 3000 })
    fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: 'private answer' } })
    await waitFor(() => expect(sessionStorage.getItem('email_draft_reply_orig-enc@me')).not.toBeNull(), { timeout: 4000 })
    expect(JSON.stringify(Object.assign({}, localStorage))).not.toContain('Salary review')
    expect(JSON.stringify(Object.assign({}, localStorage))).not.toContain('private answer')
  })

  it('server mode: a confirmed readable subject does not let the refusal fallback send in clear', async () => {
    refuseEncrypted = true
    await open('/compose?reply=orig-enc')
    await waitFor(() => expect(radio('server').disabled).toBe(false), { timeout: 3000 })
    fireEvent.change(screen.getByPlaceholderText('Write your message...'), { target: { value: 'my answer' } })
    fireEvent.click(radio('server'))
    fireEvent.click(screen.getByRole('button', { name: 'Send with a readable subject anyway' }))
    fireEvent.click(screen.getByText('Send'))
    await waitFor(() => expect(sent).toHaveLength(1), { timeout: 3000 })
    expect(sent[0].encryption_mode).toBe('server')
    const fallback = await screen.findByRole('button', { name: /^send without encryption$/i }, { timeout: 3000 })
    fireEvent.click(fallback)
    await new Promise((r) => setTimeout(r, 300))
    expect(sent).toHaveLength(1)
    expect(screen.getByRole('alert').textContent).toMatch(/replying to an encrypted message/)
    expect(screen.getByRole('button', { name: 'Send without encryption anyway' })).toBeTruthy()
  })
})

const bodyBox = () => screen.getByPlaceholderText('Write your message...') as HTMLTextAreaElement
const subjectBox = () => screen.getByPlaceholderText('Email subject') as HTMLInputElement
const sendButton = () => screen.getByText('Send') as HTMLButtonElement
const fillTo = () => fireEvent.change(screen.getByPlaceholderText('recipient@example.com'), { target: { value: 'bob@cloistr.xyz' } })

// Each test forwards its own message: opened text is remembered for the page's life.
const encryptedAs = (id: string, extra = {}) => ({ [id]: { ...encryptedOriginal, id, ...extra } })

describe('forward carries the original', () => {
  it('decrypts an unopened message first, and forwards its real subject and text', async () => {
    originals = { ...originals, ...encryptedAs('fw-1') }
    await open('/compose?forward=fw-1')
    await waitFor(() => expect(bodyBox().value).toContain('the number is 90'), { timeout: 3000 })
    expect(subjectBox().value).toBe('Fwd: Salary review')
    expect(bodyBox().value).toContain('Subject: Salary review')
    expect(bodyBox().value).not.toContain('Encrypted message')
    expect(radio('client').checked).toBe(true)
  })

  it('Send stays off while the original is still opening', async () => {
    let release = () => {}
    holdOpen = new Promise((r) => (release = r))
    originals = { ...originals, ...encryptedAs('fw-5') }
    await open('/compose?forward=fw-5')
    await screen.findByText('Opening the original message…', {}, { timeout: 3000 })
    fillTo()
    fireEvent.change(subjectBox(), { target: { value: 'typed' } })
    fireEvent.change(bodyBox(), { target: { value: 'typed note' } })
    expect(sendButton().disabled).toBe(true)
    fireEvent.click(sendButton())
    expect(sent).toHaveLength(0)
    holdOpen = null
    release()
    await waitFor(() => expect(bodyBox().value).toContain('the number is 90'), { timeout: 3000 })
    await waitFor(() => expect(sendButton().disabled).toBe(false), { timeout: 3000 })
  })

  it('nothing to forward: says so, blocks Send even with text typed, and can be tried again', async () => {
    failOpen = true
    originals = { ...originals, ...encryptedAs('fw-2') }
    await open('/compose?forward=fw-2')
    await screen.findByText(/could not be decrypted, so there is nothing to forward/, {}, { timeout: 3000 })
    fillTo()
    fireEvent.change(subjectBox(), { target: { value: 'typed' } })
    fireEvent.change(bodyBox(), { target: { value: 'typed note' } })
    expect(sendButton().disabled).toBe(true)
    fireEvent.click(sendButton())
    await new Promise((r) => setTimeout(r, 1800)) // autosave runs after 1.5 s
    expect(sent).toHaveLength(0)
    expect(sessionStorage.getItem('email_draft_forward_fw-2@me')).toBeNull()

    failOpen = false
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))
    await waitFor(() => expect(bodyBox().value).toContain('the number is 90'), { timeout: 3000 })
    expect(bodyBox().value.startsWith('typed note')).toBe(true)
    await waitFor(() => expect(sendButton().disabled).toBe(false), { timeout: 3000 })
  })

  it('brings the attachments, and names the ones it could not', async () => {
    originals = {
      ...originals,
      ...encryptedAs('fw-3', {
        attachments: [
          { attachment_id: 'ok', filename: 'good.pdf' },
          { attachment_id: 'broken', filename: 'broken.pdf' },
          { attachment_id: 'lost', filename: 'lost.pdf', missing: true },
        ],
      }),
    }
    await open('/compose?forward=fw-3')
    expect((await screen.findByText(/Not included from the original/, {}, { timeout: 3000 })).textContent).toContain('broken.pdf, lost.pdf')
    expect(screen.getByText('good.pdf')).toBeTruthy()
  })

  it('a plain message with only a formatted version is forwarded with its text', async () => {
    originals = { ...originals, 'fw-4': { ...plainOriginal, id: 'fw-4', body: '', html_body: '<style>p{}</style><p>Meet at <b>noon</b></p><p>Bye</p>' } }
    await open('/compose?forward=fw-4')
    await waitFor(() => expect(bodyBox().value).toMatch(/Meet at noon\n+Bye/), { timeout: 3000 })
    expect(bodyBox().value).not.toContain('p{}')
    expect(openCalls).toBe(0)
  })
})

describe('quote in a reply to encrypted mail', () => {
  it('is left out, not empty, when the message was not opened, and nothing is decrypted unasked', async () => {
    originals = { ...originals, ...encryptedAs('re-1') }
    await open('/compose?reply=re-1')
    await waitFor(() => expect(radio('client').checked).toBe(true), { timeout: 3000 })
    expect(bodyBox().value).not.toContain('wrote:')
    expect(openCalls).toBe(0)
  })

  it('is the decrypted text once the message was opened', async () => {
    const { openMessage } = await import('../lib/open-message')
    originals = { ...originals, ...encryptedAs('re-2') }
    await openMessage(originals['re-2'] as never, me.signer as never)
    await open('/compose?reply=re-2')
    await waitFor(() => expect(bodyBox().value).toContain('> the number is 90'), { timeout: 3000 })
    expect(radio('client').checked).toBe(true)
  })
})
