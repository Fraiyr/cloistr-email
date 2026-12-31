// @vitest-environment jsdom
/** Two people, one browser: each has their own signature and filter rules. */
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { SIGNATURE, claimPrefs, readSignature, writePref } from './account-prefs'
import { loadFilterRules, saveFilterRules, type FilterRule } from './filters'
import { adoptAccount, releaseAccount } from './page-account'

const A = 'a'.repeat(64)
const B = 'b'.repeat(64)
const rule: FilterRule = {
  id: '1', name: 'r', from: 'x', to: '', subject: '', hasAttachment: false, action: 'star', actionValue: '', enabled: true, createdAt: 1,
}
const open = (pubkey: string) => {
  adoptAccount(pubkey)
  claimPrefs(pubkey)
}

beforeEach(() => {
  localStorage.clear()
  releaseAccount()
})

describe('settings of an account', () => {
  it("are not another account's", () => {
    open(A)
    writePref(SIGNATURE, 'Ann')
    saveFilterRules([rule])
    open(B)
    expect(readSignature()).toBe('')
    expect(loadFilterRules()).toEqual([])
    writePref(SIGNATURE, 'Bob')
    open(A)
    expect(readSignature()).toBe('Ann')
    expect(loadFilterRules()).toEqual([rule])
  })

  it("stay the page's own when somebody else signs in from another tab", () => {
    open(A)
    writePref(SIGNATURE, 'Ann')
    localStorage.setItem('access_token', 't')
    localStorage.setItem('user_pubkey', B)
    expect(readSignature()).toBe('Ann')
  })

  it('from before go to the first account only', () => {
    localStorage.setItem('email_signature', 'old')
    localStorage.setItem('cloistr-email-filter-rules', JSON.stringify([rule]))
    open(A)
    expect(readSignature()).toBe('old')
    expect(loadFilterRules()).toEqual([rule])
    open(B)
    expect(readSignature()).toBe('')
    expect(loadFilterRules()).toEqual([])
    expect(localStorage.getItem('email_signature')).toBeNull()
  })

  it('from before never replace what the account has, not even an emptied signature', () => {
    open(A)
    writePref(SIGNATURE, '')
    localStorage.setItem('email_signature', 'old')
    open(A)
    expect(readSignature()).toBe('')
  })

  it('from before are kept when they cannot be taken over', () => {
    localStorage.setItem('email_signature', 'old')
    const full = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('full') })
    claimPrefs(A)
    full.mockRestore()
    expect(localStorage.getItem('email_signature')).toBe('old')
  })

  it('are neither read nor written while nobody is signed in', () => {
    localStorage.setItem('email_signature', 'old')
    expect(readSignature()).toBe('')
    expect(() => writePref(SIGNATURE, 'x')).toThrow()
  })
})
