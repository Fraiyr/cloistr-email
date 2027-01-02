// @vitest-environment jsdom
/** After a sign-out the server did not confirm, the login page says so. */
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'

vi.mock('@cloistr/auth', async (orig) => ({ ...(await orig<typeof import('@cloistr/auth')>()), useNostrAuth: () => ({ signer: null }) }))
vi.mock('../hooks/useLoginWithSigner', () => ({ useLoginWithSigner: () => ({ loginWithSigner: async () => {} }) }))
vi.mock('@cloistr/ui/components', async (orig) => ({ ...(await orig<typeof import('@cloistr/ui/components')>()), Header: () => null, LoginModal: () => null }))
import LoginPage from './LoginPage'
import { endServerSession } from '../lib/api'

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  localStorage.clear()
})

describe('sign-out while the server', () => {
  for (const [name, answer, left] of [
    ['answers', async () => new Response('{}'), false],
    ['says the session was over already', async () => new Response('{}', { status: 401 }), false],
    ['cannot reach its session store', async () => new Response('{}', { status: 503 }), true],
    ['cannot be reached', async () => Promise.reject(new Error('offline')), true],
  ] as const) {
    it(name, async () => {
      vi.stubGlobal('fetch', vi.fn(answer))
      localStorage.setItem('access_token', 'tok')
      endServerSession()
      render(<MemoryRouter><LoginPage /></MemoryRouter>)
      await new Promise((r) => setTimeout(r, 50))
      expect(screen.queryByText(/our server did not confirm it/) !== null).toBe(left)
    })
  }
})
