/**
 * threadAPI builds every /email/thread/{id} URL with encodeURIComponent, so a
 * hostile or merely unusual thread id (a slash, a percent-sign, quotes) is
 * never read by axios or an intermediary as an extra path segment.
 */
import { afterEach, describe, expect, it, vi } from 'vitest'
import { apiV2, threadAPI } from './api'

afterEach(() => {
  vi.restoreAllMocks()
})

describe('threadAPI URL encoding', () => {
  it('encodes a slash and percent sign in the thread id', async () => {
    const spy = vi.spyOn(apiV2, 'get').mockResolvedValue({ data: { thread_id: 'x', messages: [] } } as never)
    const hostile = 'abc/def%zz"quote'
    await threadAPI.get(hostile)
    expect(spy).toHaveBeenCalledWith(`/email/thread/${encodeURIComponent(hostile)}`)
    expect(spy.mock.calls[0][0]).not.toContain('abc/def%zz')
  })

  it('peek adds ?peek=1 without double-encoding the id', async () => {
    const spy = vi.spyOn(apiV2, 'get').mockResolvedValue({ data: { thread_id: 'x', messages: [] } } as never)
    await threadAPI.peek('a/b')
    expect(spy).toHaveBeenCalledWith(`/email/thread/${encodeURIComponent('a/b')}`, { params: { peek: 1 } })
  })

  it('markRead/markUnread/archive encode the id in a PATCH', async () => {
    const spy = vi.spyOn(apiV2, 'patch').mockResolvedValue({ data: {} } as never)
    await threadAPI.markRead('a b/c')
    await threadAPI.markUnread('a b/c')
    await threadAPI.archive('a b/c')
    const encoded = encodeURIComponent('a b/c')
    expect(spy).toHaveBeenNthCalledWith(1, `/email/thread/${encoded}/read`, {})
    expect(spy).toHaveBeenNthCalledWith(2, `/email/thread/${encoded}/unread`, {})
    expect(spy).toHaveBeenNthCalledWith(3, `/email/thread/${encoded}/archive`, {})
  })

  it('delete encodes the id and names the messages', async () => {
    const spy = vi.spyOn(apiV2, 'delete').mockResolvedValue({ data: {} } as never)
    await threadAPI.delete('weird?id=1', ['m1'])
    expect(spy).toHaveBeenCalledWith(`/email/thread/${encodeURIComponent('weird?id=1')}`, { data: { ids: ['m1'] } })
  })

  it('list passes group=thread alongside the other list params', async () => {
    const spy = vi.spyOn(apiV2, 'get').mockResolvedValue({ data: { threads: [], total: 0, page: 1, limit: 25 } } as never)
    await threadAPI.list({ folder: 'INBOX', page: 2 })
    expect(spy).toHaveBeenCalledWith('/email', { params: { folder: 'INBOX', page: 2, group: 'thread' } })
  })
})
