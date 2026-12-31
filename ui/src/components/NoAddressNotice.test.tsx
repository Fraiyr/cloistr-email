// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

// The shared library refuses to run on a page without its settings.
vi.hoisted(() => {
  ;(window as unknown as Record<string, unknown>).__CLOISTR_CONFIG__ = {
    environment: 'staging', baseDomain: 'example.org', relayUrl: 'wss://relay.example.org', signerUrl: 'https://signer.example.org',
    blossomUrl: 'https://files.example.org', discoveryUrl: 'https://discover.example.org', appUrl: 'https://mail.example.org',
  }
})
import { addressAPI } from '../lib/api'
import NoAddressNotice from './NoAddressNotice'

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})
const show = async (get: () => Promise<unknown>) => {
  vi.spyOn(addressAPI, 'get').mockImplementation(get as never)
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <NoAddressNotice />
    </QueryClientProvider>,
  )
  await new Promise((r) => setTimeout(r, 30))
}

describe('NoAddressNotice', () => {
  it('says what is missing and links to Me', async () => {
    await show(async () => ({ data: { has_address: false } }))
    expect(screen.getByRole('alert').textContent).toContain('You need a Cloistr address')
    expect(new URL((screen.getByRole('link') as HTMLAnchorElement).href).hostname).toBe('me.example.org')
  })
  it('shows the address the message is from', async () => {
    await show(async () => ({ data: { has_address: true, email: 'ann@cloistr.xyz' } }))
    expect(screen.getByText('From: ann@cloistr.xyz')).toBeTruthy()
    expect(screen.queryByRole('alert')).toBeNull()
  })
  it.each([
    ['there is one', async () => ({ data: { has_address: true } })],
    ['nobody can say', async () => Promise.reject(new Error('503'))],
  ])('is silent when %s', async (_n, get) => {
    await show(get)
    expect(screen.queryByRole('alert')).toBeNull()
  })
})
