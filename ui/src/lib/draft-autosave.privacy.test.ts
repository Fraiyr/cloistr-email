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
    saveDraft('email_draft_compose', draft('old'))
    claimDrafts('alice')
    expect(loadDraft('email_draft_compose')).toBeNull()
  })
})
