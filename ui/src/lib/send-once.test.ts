// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { AxiosError, AxiosHeaders } from 'axios'
import { emailAPI, type SendEmailRequest } from './api'
import { claimDrafts } from './draft-autosave'
import { sendOnce } from './send-once'

const config = { headers: new AxiosHeaders() }
const answer = (status: number, data: unknown = '<html>') => new AxiosError(String(status), 'ERR', config, null, { status, statusText: '', headers: {}, config, data })
const noAnswer = () => new AxiosError('Network Error', 'ERR_NETWORK', config)
const SENT = { status: 'sent', message_id: 'm1' }
const fast = { everyMs: 1, tries: 6 }
const build = async () => ({ to: ['b@x'], subject: 's', encryption_mode: 'none' }) as SendEmailRequest
const send = (content = 'text') => sendOnce('email_draft_compose', content, build, fast)

let post: ReturnType<typeof vi.spyOn>
let state: ReturnType<typeof vi.spyOn>
const ids = () => post.mock.calls.map((c) => (c[0] as SendEmailRequest).send_id)

beforeEach(() => {
  sessionStorage.clear()
  localStorage.clear()
  claimDrafts('me')
  post = vi.spyOn(emailAPI, 'send') as never
  state = vi.spyOn(emailAPI, 'sendState') as never
})
afterEach(() => {
  vi.restoreAllMocks()
})

describe('a message is sent once', () => {
  it.each([['nginx gave up', () => answer(504)], ['the connection broke', noAnswer], ['it is still running', () => answer(409, { code: 'SEND_IN_PROGRESS' })]])(
    'no result because %s: it asks instead of failing or sending again',
    async (_name, error) => {
      post.mockRejectedValue(error())
      state.mockResolvedValueOnce({ data: { state: 'pending' } }).mockRejectedValueOnce(noAnswer()).mockResolvedValue({ data: { state: 'sent', result: SENT } })
      await expect(send()).resolves.toEqual(SENT)
      expect(post).toHaveBeenCalledTimes(1)
    },
  )

  it('did not go out: says so, and the next try has the same id', async () => {
    post.mockRejectedValueOnce(answer(502)).mockResolvedValue({ data: SENT })
    state.mockResolvedValue({ data: { state: 'none' } })
    await expect(send()).rejects.toThrow('Your message was not sent')
    await send()
    expect(ids()).toEqual([ids()[0], ids()[0]])
  })

  it('the server cannot be reached: says so; the next try, also after a reload, has the same id', async () => {
    post.mockRejectedValueOnce(noAnswer()).mockResolvedValue({ data: SENT })
    state.mockRejectedValue(noAnswer())
    await expect(send()).rejects.toThrow('Look in Sent before you send it again')
    await send()
    expect(ids()[1]).toBe(ids()[0])
  })

  it('nobody will ever know: a deliberate second press sends, as a message of its own', async () => {
    post.mockRejectedValueOnce(answer(504)).mockResolvedValue({ data: SENT })
    state.mockResolvedValue({ data: { state: 'unknown' } })
    await expect(send()).rejects.toThrow('Look in Sent before you send it again')
    await expect(send()).resolves.toEqual(SENT)
    expect(ids()[1]).not.toBe(ids()[0])
  })

  it('nobody will ever know: the next message is not held up', async () => {
    post.mockRejectedValueOnce(answer(504)).mockResolvedValue({ data: SENT })
    state.mockResolvedValue({ data: { state: 'unknown' } })
    await expect(send('first')).rejects.toThrow()
    state.mockClear()
    await expect(send('second')).resolves.toEqual(SENT)
    expect(state).not.toHaveBeenCalled()
  })

  it('still running when the page stops asking: says so, and the next press keeps the id', async () => {
    post.mockRejectedValue(answer(504))
    state.mockResolvedValue({ data: { state: 'pending' } })
    const first = send()
    await expect(first).rejects.toThrow('still being sent')
    await expect(first).rejects.not.toThrow('Look in Sent')
    state.mockResolvedValue({ data: { state: 'sent', result: SENT } })
    await expect(send()).resolves.toEqual(SENT)
    expect(ids()[1]).toBe(ids()[0])
  })

  it('still running, and the text was changed: the new text waits, but not for ever', async () => {
    post.mockRejectedValueOnce(answer(504)).mockResolvedValue({ data: SENT })
    state.mockResolvedValue({ data: { state: 'pending' } })
    await expect(send('first')).rejects.toThrow()
    await expect(send('second')).rejects.toThrow('An earlier version of this message is still being sent')
    expect(post).toHaveBeenCalledTimes(1)
    state.mockResolvedValue({ data: { state: 'unknown' } }) // after six minutes
    await expect(send('second')).rejects.toThrow('Look in Sent')
    await expect(send('second')).resolves.toEqual(SENT)
  })

  it('the server says it cannot know: it is not asked for two more minutes', async () => {
    post.mockRejectedValueOnce(answer(504))
    state.mockResolvedValue({ data: { state: 'unknown' } })
    await expect(send()).rejects.toThrow('Look in Sent')
    expect(state).toHaveBeenCalledTimes(1)
  })

  it('changed after a try nobody answered: finds out first, and never passes the old text off as the new', async () => {
    post.mockRejectedValueOnce(noAnswer()).mockResolvedValue({ data: SENT })
    state.mockRejectedValue(noAnswer())
    await expect(send('first')).rejects.toThrow()
    state.mockResolvedValue({ data: { state: 'sent', result: SENT } })
    await expect(send('second')).rejects.toThrow('An earlier version of this message was already sent')
    expect(post).toHaveBeenCalledTimes(1)
    await send('second')
    expect(ids()[1]).not.toBe(ids()[0])
  })

  it('refused by the server: the reason is shown at once', async () => {
    post.mockRejectedValue(answer(429, { code: 'RATE_LIMITED', message: 'slow down' }))
    await expect(send()).rejects.toThrow('429')
    expect(state).not.toHaveBeenCalled()
  })

  it('a failed delivery is an error, not silence', async () => {
    post.mockResolvedValue({ data: { status: 'failed', error: 'mailbox full' } })
    await expect(send()).rejects.toThrow('mailbox full')
  })

  it('the next message gets its own id, and no text is stored with an attempt', async () => {
    post.mockResolvedValue({ data: SENT })
    await send()
    await send()
    expect(ids()[0]).not.toBe(ids()[1])
    post.mockRejectedValue(answer(429, { code: 'RATE_LIMITED' }))
    await expect(send()).rejects.toThrow()
    expect(JSON.stringify({ ...sessionStorage })).toContain('send:email_draft_compose@me')
    expect(JSON.stringify({ ...localStorage })).not.toContain('send:')
  })
})
