// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import AttachmentList from './AttachmentList'
import { RELEASE_AFTER_MS } from '../lib/save-file'

let answer: () => Promise<{ data: Record<string, unknown> }>
vi.mock('../lib/api', async (orig) => ({
  ...(await orig<typeof import('../lib/api')>()),
  emailAPI: { getAttachment: () => answer() },
}))

const revoke = vi.fn()
const clicked: string[] = []
beforeEach(() => {
  clicked.length = 0
  revoke.mockClear()
  URL.createObjectURL = (b) => { types.push((b as Blob).type); return 'blob:x' }
  URL.revokeObjectURL = revoke
  vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
    clicked.push(this.download)
  })
})
afterEach(() => { cleanup(); vi.useRealTimers(); vi.restoreAllMocks() })

const show = () =>
  render(<AttachmentList emailId="e1" signer={undefined as never} attachments={[{ attachment_id: 'a1', filename: 'f.pdf' }]} />)
const button = () => screen.getByRole('button', { name: 'Download f.pdf' }) as HTMLButtonElement

const types: string[] = []

describe('attachment download', () => {
  it('never opens as a page of Mail, whatever type the sender gave', async () => {
    types.length = 0
    answer = async () => ({ data: { data_base64: btoa('<script>'), content_type: 'text/html' } })
    show()
    fireEvent.click(button())
    await waitFor(() => expect(types).toEqual(['application/octet-stream']))
  })

  it('shows progress, ignores a second press, then saves the file', async () => {
    let finish = (_: { data: Record<string, unknown> }) => {}
    answer = () => new Promise((r) => { finish = r })
    show()
    fireEvent.click(button())
    expect(screen.getByRole('status').textContent).toBe('Downloading…')
    expect(button().disabled).toBe(true)
    finish({ data: { data_base64: btoa('hi') } })
    await waitFor(() => expect(clicked).toEqual(['f.pdf']))
    await waitFor(() => expect(screen.getByRole('status').textContent).toBe(''))
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it.each([
    ['the request fails', () => Promise.reject(new Error('timeout')), /Download failed/],
    ['there is no content', async () => ({ data: {} }), /sent no content/],
    ['it is encrypted and the signer cannot', async () => ({ data: { requires_client_decryption: true, ciphertext: '{}' } }), /signer cannot decrypt/],
  ])('says why when %s, and can be tried again', async (_name, a, text) => {
    answer = a as typeof answer
    show()
    fireEvent.click(button())
    expect((await screen.findByRole('alert')).textContent).toMatch(text)
    expect(button().disabled).toBe(false)
    expect(clicked).toEqual([])
    answer = async () => ({ data: { data_base64: btoa('hi') } })
    fireEvent.click(button())
    await waitFor(() => expect(clicked).toEqual(['f.pdf']))
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('keeps the content until the browser has had time to read it', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout'] })
    answer = async () => ({ data: { data_base64: btoa('hi') } })
    show()
    fireEvent.click(button())
    await vi.waitFor(() => expect(clicked).toEqual(['f.pdf']))
    expect(revoke).not.toHaveBeenCalled()
    vi.advanceTimersByTime(RELEASE_AFTER_MS)
    expect(revoke).toHaveBeenCalledWith('blob:x')
  })
})
