// @vitest-environment jsdom
/** Somebody else signs in from another tab while a message is being written. */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

const ALICE = 'ab'.repeat(32)
const BOB = 'cd'.repeat(32)
const provider = vi.hoisted(() => ({ keys: [] as { pubkey: string; name?: string }[], user: '', logout: vi.fn(), onLogout: () => {} }))
vi.mock('@cloistr/ui/components', async (orig) => ({
  ...(await orig<typeof import('@cloistr/ui/components')>()),
  useBackendAuth: () => ({ isAuthenticated: () => true, user: { pubkey: provider.user }, logout: provider.logout }),
  Header: ({ auth }: { auth: { onLogout: () => void } }) => {
    provider.onLogout = auth.onLogout
    return null
  },
}))
vi.mock('@cloistr/auth', async (orig) => ({
  ...(await orig<typeof import('@cloistr/auth')>()),
  useNostrAuth: () => ({ signer: null, authState: { keys: provider.keys } }),
}))
vi.mock('../lib/api', async (orig) => {
  const real = await orig<typeof import('../lib/api')>()
  return {
    ...real,
    emailAPI: { ...real.emailAPI, stats: async () => ({ data: { inbox_unread: 0 } }), createDraft: async () => ({ data: { id: 'd' } }) },
    encryptionAPI: { ...real.encryptionAPI, getCapabilities: async () => ({ data: { preferred_mode: 'none' } }) },
  }
})

import Layout from './Layout'
import ComposePage from '../routes/ComposePage'
import { claimDrafts, loadDraft } from '../lib/draft-autosave'

const signIn = (who: string) => {
  localStorage.setItem('access_token', `token-${who}`)
  localStorage.setItem('user_pubkey', who)
}
const tree = (client: QueryClient) => (
  <QueryClientProvider client={client}>
    <MemoryRouter initialEntries={['/compose']}>
      <Routes>
        <Route element={<Layout />}>
          <Route path="/compose" element={<ComposePage />} />
        </Route>
      </Routes>
    </MemoryRouter>
  </QueryClientProvider>
)
const bodyBox = () => screen.getByPlaceholderText('Write your message...') as HTMLTextAreaElement
const visible = (el: HTMLElement) => {
  for (let e: HTMLElement | null = el; e; e = e.parentElement) if (e.style.display === 'none') return false
  return true
}

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
  provider.user = ALICE
  provider.keys = []
  provider.logout.mockClear()
  vi.stubGlobal('fetch', vi.fn(async () => new Response('{}')))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

async function writing() {
  signIn(ALICE)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(tree(client))
  await act(async () => { await new Promise((r) => setTimeout(r, 50)) })
  fireEvent.change(bodyBox(), { target: { value: 'alice private words' } })
  return { view, client }
}
const otherTab = (who: string) => act(() => {
  signIn(who)
  window.dispatchEvent(new StorageEvent('storage', { key: 'user_pubkey' }))
})

describe('somebody else signs in from another tab', () => {
  it('the page hides, says so, and keeps the text under its own account', async () => {
    await writing()
    otherTab(BOB)
    expect(screen.getByRole('alertdialog').textContent).toContain('Someone else signed in here')
    expect(visible(bodyBox())).toBe(false)
    claimDrafts(BOB)
    expect(loadDraft('email_draft_compose')).toBeNull()
    claimDrafts(ALICE)
    expect(loadDraft('email_draft_compose')?.body).toBe('alice private words')
  })

  it('goes on where it was when the first person is back', async () => {
    await writing()
    otherTab(BOB)
    otherTab(ALICE)
    expect(screen.queryByRole('alertdialog')).toBeNull()
    expect(visible(bodyBox())).toBe(true)
    expect(bodyBox().value).toBe('alice private words')
  })

  it('covers open dialogs, and names both identities of one person', async () => {
    provider.keys = [{ pubkey: ALICE, name: 'Work' }, { pubkey: BOB, name: 'Private' }]
    await writing()
    otherTab(BOB)
    const notice = screen.getByRole('alertdialog')
    expect(notice.textContent).toContain('This page is for Work; you are now using Private')
    expect(notice.className).toContain('fixed inset-0')
    expect(Number(notice.style.zIndex)).toBeGreaterThan(1e6)
  })

  it("does not end the other person's session", async () => {
    await writing()
    signIn(BOB)
    act(() => provider.onLogout())
    expect(provider.logout).not.toHaveBeenCalled()
    expect(localStorage.getItem('access_token')).toBe(`token-${BOB}`)
    expect(screen.getByRole('alertdialog')).toBeTruthy()
  })

  it('an account that changes under an open page does not show the first one\'s text', async () => {
    const { view, client } = await writing()
    provider.user = BOB
    view.rerender(tree(client))
    expect(screen.getByRole('alertdialog')).toBeTruthy()
    expect(visible(bodyBox())).toBe(false)
  })

  it('a message being written survives a sign-out in another app, in this tab only', async () => {
    const { view } = await writing()
    localStorage.removeItem('access_token')
    localStorage.removeItem('user_pubkey')
    view.unmount() // the shared sign-in shows the login page
    expect(JSON.stringify(Object.assign({}, localStorage))).not.toContain('alice private words')
    claimDrafts(ALICE)
    expect(loadDraft('email_draft_compose')?.body).toBe('alice private words')
    claimDrafts(BOB)
    expect(JSON.stringify(Object.assign({}, sessionStorage))).not.toContain('alice private words')
  })

  it('signing out here keeps nothing', async () => {
    const { view } = await writing()
    provider.logout.mockImplementationOnce(() => {
      localStorage.removeItem('access_token')
      localStorage.removeItem('user_pubkey')
    })
    act(() => provider.onLogout())
    view.unmount()
    expect(JSON.stringify([{ ...localStorage }, { ...sessionStorage }])).not.toContain('alice private words')
  })

  it('mail loaded for the first person is gone when another signs in without a reload', async () => {
    signIn(ALICE)
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const view = render(tree(client))
    client.setQueryData(['emails', 'inbox'], 'alice mail')
    view.unmount() // signed out: the login page takes over
    signIn(ALICE)
    const again = render(tree(client))
    expect(client.getQueryData(['emails', 'inbox'])).toBe('alice mail')
    again.unmount()
    provider.user = BOB
    signIn(BOB)
    render(tree(client))
    expect(client.getQueryData(['emails', 'inbox'])).toBeUndefined()
    expect(screen.queryByRole('alertdialog')).toBeNull()
  })
})
