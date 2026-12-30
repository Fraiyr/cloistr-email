import { afterEach, describe, expect, it, vi } from 'vitest'
import { AxiosError, AxiosHeaders } from 'axios'
import { emailAPI } from './api'
import type { ClientModeSigner } from './client-signer'
import { deleteForever } from './trash'

const ok = (deleted: number, kept: string[] = [], remaining = 0) => ({ data: { deleted, kept, remaining, before: 'T1' } }) as never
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
    expect(api.mock.calls[0]).toEqual(['m1', { delete_auths: [], before: undefined, skip: [] }])
    const auths = api.mock.calls[1][1].delete_auths!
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
      .mockResolvedValueOnce(ok(49, ['k1'], 3))
      .mockRejectedValueOnce(needs('h1'))
      .mockResolvedValueOnce(ok(3))
    await expect(deleteForever(null, signer)).rejects.toThrow(/1 message is still in Trash/)
    expect(api).toHaveBeenCalledTimes(3)
    // Goes on from the first answer: past what was kept, and no later mail.
    expect(api.mock.calls[2][0]).toMatchObject({ before: 'T1', skip: ['k1'] })
  })

  it('says why messages stay, and never asks for ever', async () => {
    vi.spyOn(emailAPI, 'emptyTrash').mockResolvedValueOnce(ok(0, ['a', 'b'], 5)).mockResolvedValue(ok(0, [], 5))
    await expect(deleteForever(null, signer)).rejects.toThrow(/2 messages are still in Trash/)
    vi.spyOn(emailAPI, 'deleteForever').mockRejectedValue(needs('h1'))
    await expect(deleteForever('m1', null)).rejects.toThrow(/Connect your signer/)
    await expect(deleteForever('m1', signer)).rejects.toThrow('409')
    expect(signer.signEvent).toHaveBeenCalledTimes(1)
  })
})
