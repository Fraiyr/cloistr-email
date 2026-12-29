// @vitest-environment jsdom
import { beforeEach, describe, expect, it } from 'vitest'
import { claimDrafts, clearAllDrafts, clearDraft, loadDraft, saveDraft, type ComposeDraft } from './draft-autosave'

const draft = (subject: string): ComposeDraft => ({
  to: 'bob@cloistr.xyz',
  cc: '',
  subject,
  body: 'text',
  encryptionMode: 'client',
  showCc: false,
  savedAt: 1,
})

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
  claimDrafts('alice')
})

describe('draft autosave privacy', () => {
  it('a sensitive draft never reaches localStorage, and still loads', () => {
    saveDraft('email_draft_reply_x', draft('Re: Salary review'), { sensitive: true })
    expect(JSON.stringify(Object.assign({}, localStorage))).not.toContain('Salary review')
    expect(loadDraft('email_draft_reply_x')?.subject).toBe('Re: Salary review')
  })

  it('a draft that becomes sensitive is taken out of localStorage', () => {
    saveDraft('email_draft_reply_x', draft('Re: Lunch'))
    expect(localStorage.getItem('email_draft_reply_x')).not.toBeNull()
    saveDraft('email_draft_reply_x', draft('Re: Lunch'), { sensitive: true })
    expect(localStorage.getItem('email_draft_reply_x')).toBeNull()
    clearDraft('email_draft_reply_x')
    expect(loadDraft('email_draft_reply_x')).toBeNull()
  })

  it('sign-out removes every draft in both stores and nothing else', () => {
    saveDraft('email_draft_compose', draft('a'))
    saveDraft('email_draft_reply_y', draft('b'), { sensitive: true })
    localStorage.setItem('email_signature', 'sig')
    clearAllDrafts()
    expect(loadDraft('email_draft_compose')).toBeNull()
    expect(loadDraft('email_draft_reply_y')).toBeNull()
    expect(localStorage.getItem('email_signature')).toBe('sig')
  })

  it('another account signing in does not see the previous account drafts', () => {
    claimDrafts('alice')
    saveDraft('email_draft_compose', draft('alice private'))
    claimDrafts('alice')
    expect(loadDraft('email_draft_compose')?.subject).toBe('alice private')
    claimDrafts('mallory')
    expect(loadDraft('email_draft_compose')).toBeNull()
  })

  it('drafts of unknown owner (saved before owners were recorded) are removed', () => {
    localStorage.clear()
    localStorage.setItem('email_draft_compose', JSON.stringify({ v: 1, draft: draft('old') }))
    claimDrafts('alice')
    expect(loadDraft('email_draft_compose')).toBeNull()
    expect(localStorage.getItem('email_draft_compose')).toBeNull()
  })

  it('nothing is restored or saved until an account has claimed the drafts', () => {
    saveDraft('email_draft_compose', draft('alice private'))
    clearAllDrafts() // sign-out: no owner in this page load
    localStorage.setItem('email_draft_owner', 'alice')
    localStorage.setItem('email_draft_compose', JSON.stringify({ v: 1, draft: draft('alice private') }))
    expect(loadDraft('email_draft_compose')).toBeNull()
    saveDraft('email_draft_compose', draft('written before claim'))
    expect(localStorage.getItem('email_draft_compose')).not.toContain('written before claim')
  })

  it('two tabs: another account claiming localStorage does not unlock this tab\'s session drafts', () => {
    saveDraft('email_draft_reply_z', draft('Re: Salary review'), { sensitive: true })
    // Another tab signed out and mallory signed in there: localStorage now
    // belongs to mallory, but this tab's session store still holds alice's.
    localStorage.clear()
    localStorage.setItem('email_draft_owner', 'mallory')
    claimDrafts('mallory')
    expect(loadDraft('email_draft_reply_z')).toBeNull()
    expect(JSON.stringify(Object.assign({}, sessionStorage))).not.toContain('Salary review')
  })
})
