import { describe, it, expect } from 'vitest'
import { quoteBody, forwardBlock, replySubject, forwardSubject, normalizeMessageId, buildReferencesChain } from './email-compose'

describe('normalizeMessageId', () => {
  it('strips one pair of angle brackets', () => {
    expect(normalizeMessageId('<id@host>')).toBe('id@host')
  })

  it('strips doubled brackets (stored-before-fix rows)', () => {
    expect(normalizeMessageId('<<id@host>>')).toBe('id@host')
  })

  it('leaves a bare id unchanged', () => {
    expect(normalizeMessageId('id@host')).toBe('id@host')
  })

  it('trims surrounding whitespace', () => {
    expect(normalizeMessageId('  <id@host>  ')).toBe('id@host')
  })
})

describe('buildReferencesChain limit', () => {
  it('keeps the first and last 100 ids, the answered message last', () => {
    const ids = Array.from({ length: 5000 }, (_, i) => `<${i}@x>`)
    const chain = buildReferencesChain(ids.join(' '), '<parent@x>')
    expect(chain).toHaveLength(200)
    expect([chain[0], chain[99], chain[100], chain[199]]).toEqual(['0@x', '99@x', '4901@x', 'parent@x'])
  })
})

describe('buildReferencesChain', () => {
  it('appends the normalised parent id to the normalised existing references', () => {
    expect(buildReferencesChain('<a@h> <b@h>', '<c@h>')).toEqual(['a@h', 'b@h', 'c@h'])
  })

  it('handles a parent with no prior references', () => {
    expect(buildReferencesChain(undefined, '<c@h>')).toEqual(['c@h'])
  })

  it('handles a parent with no message id', () => {
    expect(buildReferencesChain('<a@h>', undefined)).toEqual(['a@h'])
  })

  it('never emits a bracketed id (R22: the server adds exactly one pair on send)', () => {
    const chain = buildReferencesChain('<<a@h>>', '<<b@h>>')
    expect(chain.every((id) => !id.includes('<') && !id.includes('>'))).toBe(true)
  })
})

describe('replySubject', () => {
  it('prepends Re: when not already present', () => {
    expect(replySubject('Hello world')).toBe('Re: Hello world')
  })

  it('does not double-prefix when already Re:', () => {
    expect(replySubject('Re: Hello world')).toBe('Re: Hello world')
  })

  it('handles empty subject', () => {
    expect(replySubject('')).toBe('Re: ')
  })
})

describe('forwardSubject', () => {
  it('prepends Fwd: when not already present', () => {
    expect(forwardSubject('Hello world')).toBe('Fwd: Hello world')
  })

  it('does not double-prefix when already Fwd:', () => {
    expect(forwardSubject('Fwd: Hello world')).toBe('Fwd: Hello world')
  })
})

describe('quoteBody', () => {
  it('prefixes every line with >', () => {
    const result = quoteBody('alice@example.com', '2026-08-20', 'line1\nline2')
    expect(result).toContain('> line1')
    expect(result).toContain('> line2')
  })

  it('includes the sender and date in the attribution line', () => {
    const result = quoteBody('alice@example.com', '2026-08-20', 'hello')
    expect(result).toContain('alice@example.com')
    expect(result).toContain('2026-08-20')
  })

  it('handles empty body without throwing', () => {
    expect(() => quoteBody('a@b.com', '2026-01-01', '')).not.toThrow()
    const result = quoteBody('a@b.com', '2026-01-01', '')
    expect(result).toContain('> ')
  })

  it('returns a string starting with a newline so cursor lands above the quote', () => {
    const result = quoteBody('a@b.com', '2026-01-01', 'text')
    expect(result.startsWith('\n')).toBe(true)
  })
})

describe('forwardBlock', () => {
  it('includes original sender, date, subject, and body', () => {
    const result = forwardBlock('alice@example.com', '2026-08-20', 'Original Subject', 'original body')
    expect(result).toContain('alice@example.com')
    expect(result).toContain('2026-08-20')
    expect(result).toContain('Original Subject')
    expect(result).toContain('original body')
  })

  it('contains the forwarded-message header', () => {
    const result = forwardBlock('a@b.com', '2026-01-01', 'S', 'body')
    expect(result).toContain('Forwarded message')
  })

  it('handles empty body', () => {
    expect(() => forwardBlock('a@b.com', '2026-01-01', 'S', '')).not.toThrow()
  })
})
