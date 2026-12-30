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
    expect(JSON.stringify(Object.assign({}, localStorage))).toContain('Lunch')
    saveDraft('email_draft_reply_x', draft('Re: Lunch'), { sensitive: true })
    expect(JSON.stringify(Object.assign({}, localStorage))).not.toContain('Lunch')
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

  it('keeps the first account\'s text for its own next sign-in, for a week', () => {
    saveDraft('email_draft_compose', { ...draft('alice private'), savedAt: Date.now() })
    claimDrafts('mallory')
    saveDraft('email_draft_compose', { ...draft('mallory own'), savedAt: Date.now() })
    claimDrafts('alice')
    expect(loadDraft('email_draft_compose')?.subject).toBe('alice private')
    claimDrafts('mallory')
    expect(loadDraft('email_draft_compose')?.subject).toBe('mallory own')

    claimDrafts('alice')
    saveDraft('email_draft_compose', { ...draft('alice private'), savedAt: Date.now() - 8 * 24 * 3600 * 1000 })
    claimDrafts('mallory')
    expect(JSON.stringify(Object.assign({}, localStorage))).not.toContain('alice private')
  })

  it('a page that is still the first account\'s saves under its own name, not the new one\'s', () => {
    saveDraft('email_draft_compose', { ...draft('alice private'), savedAt: Date.now() })
    // Another tab: mallory has signed in and has a draft of her own.
    localStorage.setItem('email_draft_compose@mallory', JSON.stringify({ v: 1, draft: { ...draft('mallory own'), savedAt: Date.now() } }))
    saveDraft('email_draft_compose', { ...draft('alice private, more'), savedAt: Date.now() })
    claimDrafts('mallory')
    expect(loadDraft('email_draft_compose')?.subject).toBe('mallory own')
  })

  it('drafts stored before this change go to the account they belonged to', () => {
    localStorage.clear()
    localStorage.setItem('email_draft_owner', 'alice')
    localStorage.setItem('email_draft_compose', JSON.stringify({ v: 1, draft: { ...draft('old alice'), savedAt: Date.now() } }))
    claimDrafts('mallory')
    expect(loadDraft('email_draft_compose')).toBeNull()
    claimDrafts('alice')
    expect(loadDraft('email_draft_compose')?.subject).toBe('old alice')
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
