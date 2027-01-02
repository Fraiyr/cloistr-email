import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { TEST_CONFIG } from '../test-config'

// serviceConfig resolves at module load, from whatever /config.js wrote to
// window before the bundle ran. Each case sets that global, then imports a
// fresh copy of the module.
async function loadWith(runtime: Record<string, string> | undefined) {
  vi.stubGlobal('window', runtime ? { __CLOISTR_CONFIG__: runtime } : {})
  vi.resetModules()
  return import('./serviceConfig')
}

describe('serviceConfig', () => {
  beforeEach(() => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
  })

  it('names what is missing instead of guessing production when the container wrote no config', async () => {
    await expect(loadWith(undefined)).rejects.toMatchObject({
      name: 'RuntimeConfigError',
      keys: expect.arrayContaining(['signerUrl', 'relayUrl', 'environment']),
    })
  })

  it('uses the signer the container wrote, so one image can serve staging', async () => {
    const { SIGNER_URL, serviceConfig } = await loadWith({
      ...TEST_CONFIG,
      signerUrl: 'https://signer.staging.cloistr.xyz',
      environment: 'staging',
    })
    expect(SIGNER_URL).toBe('https://signer.staging.cloistr.xyz')
    expect(serviceConfig.environment).toBe('staging')
  })

  it('derives the signer host for display', async () => {
    const { SIGNER_HOST } = await loadWith({ ...TEST_CONFIG, signerUrl: 'https://signer.staging.cloistr.xyz' })
    expect(SIGNER_HOST).toBe('signer.staging.cloistr.xyz')
  })

  it('shows a malformed signer value as given instead of throwing at import', async () => {
    // The reader passes a bad runtime value through on purpose (a visible
    // failure beats silently reaching production). Parsing it must not turn
    // that into a module-load exception, which would blank the whole page.
    const { SIGNER_URL, SIGNER_HOST } = await loadWith({ ...TEST_CONFIG, signerUrl: 'signer.staging' })
    expect(SIGNER_URL).toBe('signer.staging')
    expect(SIGNER_HOST).toBe('signer.staging')
  })

  it('treats an empty substituted value as missing, never as production', async () => {
    await expect(loadWith({ ...TEST_CONFIG, signerUrl: '' })).rejects.toMatchObject({ keys: ['signerUrl'] })
  })
})
