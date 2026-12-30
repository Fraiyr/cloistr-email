// @vitest-environment jsdom
/** Two tabs share localStorage; each page keeps to the account it opened with. */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { InternalAxiosRequestConfig } from 'axios'

type Page = { api: typeof import('./api'); account: typeof import('./page-account'); sent: InternalAxiosRequestConfig[] }

/** A page of its own: fresh modules, shared localStorage. */
async function openPage(pubkey: string): Promise<Page> {
  vi.resetModules()
  const api = await import('./api')
  const account = await import('./page-account')
  const sent: InternalAxiosRequestConfig[] = []
  for (const client of [api.api, api.apiV2]) {
    client.defaults.adapter = async (config) => {
      sent.push(config)
      return { data: {}, status: 200, statusText: '', headers: {}, config }
    }
  }
  account.adoptAccount(pubkey, localStorage.getItem('access_token'))
  return { api, account, sent }
}
const signIn = (who: string) => {
  localStorage.setItem('access_token', `token-${who}`)
  localStorage.setItem('user_pubkey', who)
}

beforeEach(() => {
  localStorage.clear()
})
afterEach(() => {
  vi.restoreAllMocks()
})

describe('two people, one browser', () => {
  it("the first page sends nothing once somebody else has signed in, a draft included", async () => {
    signIn('alice')
    const first = await openPage('alice')
    await first.api.emailAPI.stats()
    expect(first.sent[0].headers.Authorization).toBe('Bearer token-alice')
    expect(first.sent[0].headers['X-Mail-Account']).toBe('alice')

    signIn('bob')
    const second = await openPage('bob')
    await expect(first.api.emailAPI.createDraft({ to: 'x', subject: 's', body: 'alice private', encryption_mode: 'none' } as never)).rejects.toThrow('Someone else signed in here')
    await expect(first.api.contactAPI.list()).rejects.toThrow('Someone else signed in here')
    expect(first.sent).toHaveLength(1)

    await second.api.emailAPI.stats()
    expect(second.sent[0].headers.Authorization).toBe('Bearer token-bob')
  })

  it('goes on when the first person signs in again, and with a renewed token', async () => {
    signIn('alice')
    const page = await openPage('alice')
    localStorage.setItem('access_token', 'token-alice-2')
    await page.api.emailAPI.stats()
    signIn('bob')
    await expect(page.api.emailAPI.stats()).rejects.toThrow()
    signIn('alice')
    await page.api.emailAPI.stats()
    expect(page.sent).toHaveLength(2)
  })

  it('saves unsent text once, at the moment the account changes', async () => {
    signIn('alice')
    const { account } = await openPage('alice')
    const save = vi.fn()
    account.onLeaveAccount(save)
    signIn('bob')
    expect(() => account.tokenForRequest()).toThrow()
    expect(() => account.tokenForRequest()).toThrow()
    expect(save).toHaveBeenCalledTimes(1)
  })

  it('stops when the server says the token is somebody else\'s', async () => {
    signIn('alice')
    const page = await openPage('alice')
    const save = vi.fn()
    page.account.onLeaveAccount(save)
    page.api.apiV2.defaults.adapter = async (config) => {
      const { AxiosError } = await import('axios')
      throw new AxiosError('409', 'ERR', config, null, { data: { code: 'ACCOUNT_CHANGED' }, status: 409, statusText: '', headers: {}, config })
    }
    await expect(page.api.emailAPI.stats()).rejects.toThrow('Someone else signed in here')
    expect(save).toHaveBeenCalledTimes(1)
  })

  it('names its account without a token too, and stays stopped once refused', async () => {
    signIn('alice')
    const page = await openPage('alice')
    localStorage.clear() // signed out in another tab
    await page.api.emailAPI.stats()
    expect(page.sent[0].headers['X-Mail-Account']).toBe('alice')
    expect(page.sent[0].headers.Authorization).toBeUndefined()

    page.account.accountRefused() // the shared cookie is somebody else's
    expect(() => page.account.tokenForRequest()).toThrow('Someone else signed in here')
    signIn('alice')
    expect(page.account.tokenForRequest()).toBe('token-alice')
  })

  it('a stored name that does not match the confirmed token is corrected, not obeyed', async () => {
    localStorage.setItem('access_token', 'token-alice')
    localStorage.setItem('user_pubkey', 'stale')
    const page = await openPage('alice')
    await page.api.emailAPI.stats()
    expect(localStorage.getItem('user_pubkey')).toBe('alice')
  })
})
