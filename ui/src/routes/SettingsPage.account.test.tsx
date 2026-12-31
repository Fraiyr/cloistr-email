// @vitest-environment jsdom
/** The signature is saved for the account; the page offers no box that does nothing. */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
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

  it('has no box without effect, and says so to who had ticked it, until they save', async () => {
    localStorage.setItem('email_default_encrypt', 'true')
    await open()
    expect(screen.queryAllByRole('checkbox')).toEqual([])
    expect(screen.getByRole('status').textContent).toContain('never had any effect')
    fireEvent.click(screen.getByText('Save Settings'))
    await screen.findByText('Settings saved')
    expect(screen.queryByRole('status')).toBeNull()
    expect(localStorage.getItem('email_default_encrypt')).toBeNull()
  })

  it('does not bother somebody whose messages do start encrypted', async () => {
    localStorage.setItem('email_default_encrypt', 'true')
    mode.preferred = 'client'
    await open()
    await vi.waitFor(() => expect(screen.queryByRole('status')).toBeNull())
  })
})
