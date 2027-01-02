/**
 * Test setup: what the container's /config.js gives every page. Without it the
 * shared packages refuse to start rather than guess a server. The hosts cannot
 * exist (.invalid), so no test can reach a real one.
 */
import { beforeEach } from 'vitest'

export const TEST_CONFIG = {
  relayUrl: 'wss://relay.cloistr.invalid',
  blossomUrl: 'https://files.cloistr.invalid',
  discoveryUrl: 'https://discover.cloistr.invalid',
  signerUrl: 'https://signer.cloistr.invalid',
  appUrl: 'https://mail.cloistr.invalid',
  environment: 'test',
  baseDomain: 'cloistr.invalid',
}

const provide = () => {
  if (typeof window === 'undefined') return
  const page = window as unknown as Record<string, unknown>
  page.__CLOISTR_CONFIG__ ??= { ...TEST_CONFIG } // a test that brings its own keeps it
}
provide() // for modules that read it as they load
beforeEach(provide)
