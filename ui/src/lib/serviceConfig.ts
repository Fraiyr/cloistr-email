/**
 * Service hosts for this app, resolved once at module load.
 *
 * Every production hostname the frontend talks to goes through here, never a
 * local literal. The container writes /config.js at startup (see
 * nginx.conf.template) and index.html loads it before the bundle, so one image
 * serves every environment. A missing host is an error that names it, never a
 * guess at production. The dev server has no /config.js and needs VITE_RELAY_URL,
 * VITE_BLOSSOM_URL, VITE_DISCOVERY_URL and VITE_SIGNER_URL, and a page config or
 * a cloistr.xyz hostname for the environment.
 */
import { getServiceConfig } from '@cloistr/collab-common/config'

export const serviceConfig = getServiceConfig()

export const SIGNER_URL = serviceConfig.signerUrl

/**
 * The signer's host, for display. Falls back to the raw value when it does not
 * parse: the reader passes a malformed runtime value through on purpose, and
 * throwing here at import would blank the page instead of failing visibly.
 */
export const SIGNER_HOST = (() => {
  try {
    return new URL(SIGNER_URL).host
  } catch {
    return SIGNER_URL
  }
})()
