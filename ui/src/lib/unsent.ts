/**
 * Whether the page holds a message that has not been sent, for a sign-out to
 * ask about. Compose reports it; nothing else on the page has unsaved text.
 */
export type Unsent = 'none' | 'saved' | 'saved-without-files' | 'unsaved'

let report: (() => Unsent) | null = null

export function reportUnsent(f: () => Unsent): () => void {
  report = f
  return () => {
    if (report === f) report = null
  }
}

export const unsentState = (): Unsent => report?.() ?? 'none'
