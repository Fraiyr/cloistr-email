import { afterEach, describe, expect, it, vi } from 'vitest'
import { AxiosError, AxiosHeaders } from 'axios'
import { emailAPI } from './api'
import type { ClientModeSigner } from './client-signer'
import { deleteForever } from './trash'

const ok = (deleted: number, kept = 0, remaining = 0) => ({ data: { deleted, kept, remaining } }) as never
const needs = (...hashes: string[]) => {
  const config = { headers: new AxiosHeaders() }
  return new AxiosError('409', 'ERR', config, null, { status: 409, statusText: '', headers: {}, config, data: { code: 'FILES_NEED_SIGNATURE', hashes } })
}
const signer = { signEvent: vi.fn(async (e: object) => ({ ...e, sig: 's' })) } as unknown as ClientModeSigner

afterEach(() => {
  vi.restoreAllMocks()
  vi.mocked(signer.signEvent).mockClear()
})

describe('deleteForever', () => {
  it('asks the signer once per file, and only when the server needs it', async () => {
    const api = vi.spyOn(emailAPI, 'deleteForever').mockRejectedValueOnce(needs('h1', 'h2')).mockResolvedValueOnce(ok(1))
    await deleteForever('m1', signer)
    expect(api.mock.calls[0]).toEqual(['m1', []])
    const auths = api.mock.calls[1][1]!
    expect(auths.map((a) => a.tags.filter((t) => t[0] !== 'expiration'))).toEqual([
      [['t', 'delete'], ['x', 'h1']],
      [['t', 'delete'], ['x', 'h2']],
    ])

    vi.mocked(signer.signEvent).mockClear()
    api.mockResolvedValueOnce(ok(1))
    await deleteForever('m2', signer)
    expect(signer.signEvent).not.toHaveBeenCalled()
  })

  it('empties Trash batch by batch', async () => {
    const api = vi.spyOn(emailAPI, 'emptyTrash')
      .mockResolvedValueOnce(ok(50, 0, 3))
      .mockRejectedValueOnce(needs('h1'))
      .mockResolvedValueOnce(ok(3))
    await deleteForever(null, signer)
    expect(api).toHaveBeenCalledTimes(3)
  })

  it('says why messages stay, and never asks for ever', async () => {
    vi.spyOn(emailAPI, 'emptyTrash').mockResolvedValue(ok(0, 2, 5))
    await expect(deleteForever(null, signer)).rejects.toThrow(/2 messages are still in Trash/)
    vi.spyOn(emailAPI, 'deleteForever').mockRejectedValue(needs('h1'))
    await expect(deleteForever('m1', null)).rejects.toThrow(/Connect your signer/)
    await expect(deleteForever('m1', signer)).rejects.toThrow('409')
    expect(signer.signEvent).toHaveBeenCalledTimes(1)
  })
})
