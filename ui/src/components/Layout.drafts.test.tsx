// @vitest-environment jsdom
/**
 * Opening a page directly as another account must not show the previous
 * account's saved draft. A child page's effects run before the parent's, so
 * Layout claims the drafts during render, before ComposePage can restore one.
 */
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { useEffect } from 'react'

const MALLORY = 'cd'.repeat(32)

vi.mock('@cloistr/ui/components', async (importOriginal) => {
  const real = await importOriginal<typeof import('@cloistr/ui/components')>()
  return {
    ...real,
    useBackendAuth: () => ({ isAuthenticated: () => true, user: { pubkey: MALLORY }, logout: () => {} }),
    Header: () => null,
  }
})

import Layout from './Layout'
import { loadDraft } from '../lib/draft-autosave'

const seen: Array<string | null> = []
function RestoringPage() {
  useEffect(() => {
    seen.push(loadDraft('email_draft_compose')?.subject ?? null)
  }, [])
  return null
}

afterEach(() => {
  cleanup()
  localStorage.clear()
  sessionStorage.clear()
  seen.length = 0
})

describe('drafts and the signed-in account', () => {
  it("a page opened directly as another account does not restore the previous account's draft", () => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response('{}')))
    const alice = 'ab'.repeat(32)
    const stored = JSON.stringify({ v: 1, draft: { to: 'x@y.z', cc: '', subject: 'alice private', body: 'b', encryptionMode: 'none', showCc: false, savedAt: 1 } })
    localStorage.setItem('email_draft_owner', alice)
    localStorage.setItem('email_draft_compose', stored)
    render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter initialEntries={['/compose']}>
          <Routes>
            <Route element={<Layout />}>
              <Route path="/compose" element={<RestoringPage />} />
            </Route>
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(seen).toEqual([null])
    expect(localStorage.getItem('email_draft_compose')).toBeNull()
    vi.unstubAllGlobals()
  })
})
