// @vitest-environment jsdom
/** The signature is saved for the account; the page offers no box that does nothing. */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { adoptAccount } from '../lib/page-account'

const mode = vi.hoisted(() => ({ preferred: 'none' }))
vi.mock('../lib/api', async (orig) => ({
  ...(await orig<typeof import('../lib/api')>()),
  encryptionAPI: {
    getCapabilities: async () => ({ data: { preferred_mode: mode.preferred } }),
    setPreferredMode: async () => ({ data: {} }),
  },
}))

const A = 'a'.repeat(64)
beforeEach(() => {
  localStorage.clear()
  mode.preferred = 'none'
  adoptAccount(A)
})
afterEach(cleanup)

async function open() {
  const { default: SettingsPage } = await import('./SettingsPage')
  render(<QueryClientProvider client={new QueryClient()}><SettingsPage /></QueryClientProvider>)
}

describe('Settings', () => {
  it("saves the signature as the account's own", async () => {
    await open()
    fireEvent.change(screen.getByPlaceholderText(/Your signature text/), { target: { value: 'Ann' } })
    fireEvent.click(screen.getByText('Save Settings'))
    await screen.findByText('Settings saved')
    expect(localStorage.getItem(`email_signature@${A}`)).toBe('Ann')
    expect(localStorage.getItem('email_signature')).toBeNull()
  })

  it('has no box without effect, and says what happens without a key', async () => {
    await open()
    expect(screen.queryAllByRole('checkbox')).toEqual([])
    expect(screen.getByText(/Mail does not ask first/)).toBeTruthy()
  })
})

describe('the box that did nothing', () => {
  const notice = () => screen.queryByText(/that box did nothing/)

  it('is owned up to once per account, in the inbox and in Settings', async () => {
    localStorage.setItem('email_default_encrypt', 'true')
    await open()
    await waitFor(() => expect(notice()).toBeTruthy())
    fireEvent.click(screen.getByText('Got it'))
    expect(notice()).toBeNull()
    cleanup()
    const { default: OldEncryptNotice } = await import('../components/OldEncryptNotice')
    const inbox = () => render(<QueryClientProvider client={new QueryClient()}><MemoryRouter><OldEncryptNotice /></MemoryRouter></QueryClientProvider>)
    inbox()
    await new Promise((r) => setTimeout(r, 50))
    expect(notice()).toBeNull()
    cleanup()
    adoptAccount('b'.repeat(64))
    inbox()
    await waitFor(() => expect(notice()).toBeTruthy())
    expect(screen.getByRole('link').getAttribute('href')).toBe('/settings')
  })

  it.each([['true', 'client'], ['false', 'none'], [null, 'none']])('is not mentioned when it was %s and new messages start with %s', async (box, preferred) => {
    if (box) localStorage.setItem('email_default_encrypt', box)
    mode.preferred = preferred
    await open()
    await new Promise((r) => setTimeout(r, 50))
    expect(notice()).toBeNull()
  })
})
