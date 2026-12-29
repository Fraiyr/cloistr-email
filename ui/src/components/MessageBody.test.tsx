// @vitest-environment jsdom
import { describe, it, expect, beforeEach } from 'vitest'
import { render, screen, fireEvent, cleanup } from '@testing-library/react'
import MessageBody, { BODY_VIEW_KEY, MESSAGE_FRAME_SANDBOX } from './MessageBody'

const HTML = '<p>Hello <b>formatted</b></p>'
const REMOTE_HTML = '<p>Hi</p><img src="https://t.test/pixel.gif">'

const frame = () => screen.queryByTitle('Message') as HTMLIFrameElement | null

describe('MessageBody', () => {
  beforeEach(() => {
    cleanup()
    localStorage.clear()
  })

  it('shows HTML formatted by default (R1)', () => {
    render(<MessageBody text="Hello plain" html={HTML} />)
    expect(frame()).not.toBeNull()
    expect(frame()!.getAttribute('srcdoc')).toContain('<b>formatted</b>')
    expect(screen.queryByText('Hello plain')).toBeNull()
    expect(screen.getByRole('button', { name: 'Formatted' }).getAttribute('aria-pressed')).toBe('true')
  })

  it('frame sandbox is exactly popups only, with no referrer (R5, R8, R9)', () => {
    render(<MessageBody text="x" html={HTML} />)
    const f = frame()!
    expect(f.getAttribute('sandbox')).toBe(MESSAGE_FRAME_SANDBOX)
    expect(MESSAGE_FRAME_SANDBOX).toBe('allow-popups allow-popups-to-escape-sandbox')
    expect(f.getAttribute('referrerpolicy')).toBe('no-referrer')
    expect(f.hasAttribute('src')).toBe(false)
  })

  it('switch shows plain text and is remembered on this device (R2, R3)', () => {
    render(<MessageBody text="Hello plain" html={HTML} />)
    fireEvent.click(screen.getByRole('button', { name: 'Plain text' }))
    expect(frame()).toBeNull()
    expect(screen.getByText('Hello plain')).toBeTruthy()
    expect(localStorage.getItem(BODY_VIEW_KEY)).toBe('plain')

    cleanup()
    render(<MessageBody text="Another plain" html={HTML} />)
    expect(frame()).toBeNull()
    expect(screen.getByText('Another plain')).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Plain text' }).getAttribute('aria-pressed')).toBe('true')

    fireEvent.click(screen.getByRole('button', { name: 'Formatted' }))
    expect(frame()).not.toBeNull()
    expect(localStorage.getItem(BODY_VIEW_KEY)).toBe('formatted')
  })

  it('switch is a labelled group of real buttons, 44 px tall (R2)', () => {
    render(<MessageBody text="x" html={HTML} />)
    expect(screen.getByRole('group', { name: 'Message view' })).toBeTruthy()
    for (const name of ['Formatted', 'Plain text']) {
      const b = screen.getByRole('button', { name })
      expect(b.tagName).toBe('BUTTON')
      expect(b.className).toContain('min-h-[44px]')
    }
  })

  it('no HTML part: plain text and no switch (R4)', () => {
    render(<MessageBody text="Only plain" html={null} />)
    expect(screen.getByText('Only plain')).toBeTruthy()
    expect(frame()).toBeNull()
    expect(screen.queryByRole('group', { name: 'Message view' })).toBeNull()
  })

  it('remote images stay blocked until Show images, for this message only (R6, R7)', () => {
    const { rerender } = render(<MessageBody text="x" html={REMOTE_HTML} />)
    expect(screen.getByText('This message has remote images.')).toBeTruthy()
    expect(frame()!.getAttribute('srcdoc')).toContain('img-src data: cid:;')

    fireEvent.click(screen.getByRole('button', { name: 'Show images' }))
    expect(screen.queryByText('This message has remote images.')).toBeNull()
    expect(frame()!.getAttribute('srcdoc')).toContain('img-src data: cid: https:')

    rerender(<MessageBody text="y" html={REMOTE_HTML + '<p>another message</p>'} />)
    expect(screen.getByText('This message has remote images.')).toBeTruthy()
    expect(frame()!.getAttribute('srcdoc')).not.toContain('img-src data: cid: https:')
  })

  it('no remote notice when there is nothing remote (R7)', () => {
    render(<MessageBody text="x" html={HTML} />)
    expect(screen.queryByText('This message has remote images.')).toBeNull()
  })

  it('frame fills most of the screen instead of a 300 px box (R10)', () => {
    render(<MessageBody text="x" html={HTML} />)
    expect(frame()!.style.height).toBe('max(300px, 70vh)')
    expect(frame()!.className).toContain('w-full')
  })
})
