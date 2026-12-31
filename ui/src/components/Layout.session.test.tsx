// @vitest-environment jsdom
/** The header's sign-out handler also tells Mail's own server. */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, render } from '@testing-library/react'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

const captured = vi.hoisted(() => ({ onLogout: () => {} }))
// Like the real one: the token is gone from storage once this returns.
const logout = vi.hoisted(() => vi.fn(() => localStorage.removeItem('access_token')))

vi.mock('@cloistr/ui/components', async (importOriginal) => {
  const real = await importOriginal<typeof import('@cloistr/ui/components')>()
  return {
    ...real,
    useBackendAuth: () => ({ isAuthenticated: () => true, user: { pubkey: 'ab'.repeat(32) }, logout }),
    Header: ({ auth }: { auth: { onLogout: () => void } }) => {
      captured.onLogout = auth.onLogout
      return null
    },
  }
})

import Layout from './Layout'
import { reportUnsent, type Unsent } from '../lib/unsent'

let at: { state: unknown }
function Where() {
  at = useLocation()
  return null
}

describe('Layout session handling', () => {
  const fetchMock = vi.fn()

  beforeEach(() => {
    vi.stubGlobal('fetch', fetchMock)
    logout.mockClear()
    fetchMock.mockReset()
    localStorage.setItem('email_signature', 'sig') // kept per browser until now
    render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter initialEntries={['/inbox']}>
          <Layout />
          <Where />
        </MemoryRouter>
      </QueryClientProvider>,
    )
  })

  afterEach(() => {
    cleanup()
    vi.unstubAllGlobals()
    localStorage.clear()
  })

  const serverCalls = () => fetchMock.mock.calls.filter(([url]) => String(url).endsWith('/api/v1/auth/logout'))

  it('sign-out removes every saved draft from this browser, not the signature, which is now the account\'s', () => {
    localStorage.setItem('email_draft_compose', '{"v":1,"draft":{}}')
    sessionStorage.setItem('email_draft_reply_x', '{"v":1,"draft":{}}')
    fetchMock.mockResolvedValue(new Response('{}'))
    captured.onLogout()
    expect(localStorage.getItem('email_draft_compose')).toBeNull()
    expect(sessionStorage.getItem('email_draft_reply_x')).toBeNull()
    expect(localStorage.getItem('email_signature')).toBeNull()
    expect(localStorage.getItem(`email_signature@${'ab'.repeat(32)}`)).toBe('sig')
  })

  it('asks before it loses an unsaved message, and says where a saved one is', () => {
    const ask = vi.spyOn(window, 'confirm').mockReturnValue(false)
    fetchMock.mockResolvedValue(new Response('{}'))
    let state: Unsent = 'unsaved'
    const stop = reportUnsent(() => state)
    captured.onLogout()
    expect(ask).toHaveBeenCalledOnce()
    expect(logout).not.toHaveBeenCalled()
    state = 'saved'
    act(() => captured.onLogout())
    expect(ask).toHaveBeenCalledOnce()
    expect(logout).toHaveBeenCalledOnce()
    expect(at.state).toEqual({ notice: 'Your message is saved in Drafts.' })
    state = 'saved-without-files'
    act(() => captured.onLogout())
    expect(ask).toHaveBeenCalledTimes(2)
    expect(ask.mock.lastCall?.[0]).toContain('the attached files are not')
    expect(logout).toHaveBeenCalledOnce()
    stop()
    ask.mockRestore()
  })

  it('sends the current token to the server, then clears the page', () => {
    localStorage.setItem('access_token', 'tok')
    fetchMock.mockResolvedValue(new Response('{}'))
    captured.onLogout()
    expect(serverCalls()).toHaveLength(1)
    expect(serverCalls()[0][1]).toMatchObject({
      method: 'POST',
      keepalive: true,
      headers: { Authorization: 'Bearer tok' },
    })
    expect(logout).toHaveBeenCalledOnce()
  })

  it('clears the page even when the server cannot be reached', async () => {
    localStorage.setItem('access_token', 'tok')
    fetchMock.mockRejectedValue(new Error('offline'))
    captured.onLogout()
    await Promise.resolve()
    expect(logout).toHaveBeenCalledOnce()
  })

  it('does not call the server without a token', () => {
    captured.onLogout()
    expect(serverCalls()).toHaveLength(0)
    expect(logout).toHaveBeenCalledOnce()
  })
})
