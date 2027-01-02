// @vitest-environment jsdom
/** Somebody who had chosen encryption on our server is told once, and chooses. */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

const account = vi.hoisted(() => ({ mode: 'server', fail: false, saved: [] as string[] }))
vi.mock('../lib/api', async (orig) => ({
  ...(await orig<typeof import('../lib/api')>()),
  encryptionAPI: {
    getCapabilities: async () => ({ data: { preferred_mode: account.mode } }),
    setPreferredMode: async (mode: string) => {
      if (account.fail) throw new Error('503')
      account.saved.push(mode)
      account.mode = mode
    },
  },
}))
import ServerModeGoneNotice from './ServerModeGoneNotice'
import { claimDrafts, loadDraft } from '../lib/draft-autosave'

const show = () =>
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <ServerModeGoneNotice />
    </QueryClientProvider>,
  )

beforeEach(() => {
  Object.assign(account, { mode: 'server', fail: false, saved: [] })
})
afterEach(cleanup)

describe('the notice that encryption on our server is gone', () => {
  it.each([['Keep encrypting, in my browser', 'client'], ['Start without encryption', 'none']])('%s: saves the choice and does not come back', async (button, mode) => {
    show()
    expect((await screen.findByRole('status')).textContent).toContain('our server saw the text')
    fireEvent.click(screen.getByRole('button', { name: button }))
    await waitFor(() => expect(screen.queryByRole('status')).toBeNull())
    expect(account.saved).toEqual([mode])
    cleanup()
    show()
    await new Promise((r) => setTimeout(r, 30))
    expect(screen.queryByRole('status')).toBeNull()
  })

  it('stays and says so when the choice could not be saved', async () => {
    account.fail = true
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Start without encryption' }))
    expect((await screen.findByRole('alert')).textContent).toContain('could not be saved')
    expect(screen.getByRole('status')).toBeTruthy()
  })

  it.each(['none', 'client'])('is silent for somebody with the choice %s', async (mode) => {
    account.mode = mode
    show()
    await new Promise((r) => setTimeout(r, 30))
    expect(screen.queryByRole('status')).toBeNull()
  })
})

it('a draft an older page saved for that way opens encrypted, never in clear', () => {
  localStorage.clear()
  claimDrafts('me')
  localStorage.setItem('email_draft_compose@me', JSON.stringify({ v: 1, draft: { to: 'a@b.c', cc: '', subject: 's', body: 'b', encryptionMode: 'server', showCc: false, savedAt: 1 } }))
  expect(loadDraft('email_draft_compose')?.encryptionMode).toBe('client')
})
