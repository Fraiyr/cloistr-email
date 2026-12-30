import { isAxiosError } from 'axios'
import { emailAPI, type SignedNostrEvent } from './api'
import type { ClientModeSigner } from './client-signer'

const AUTH_TTL_SECONDS = 600

/**
 * Deletes one message in Trash for good, or all of Trash when id is null.
 *
 * Files the user's own key stored can only be deleted with that key. The server
 * answers with their hashes, the signer permits each deletion, and the server
 * is asked again. It keeps a message whose files could not be deleted; this
 * then throws, with a text for the user.
 */
export async function deleteForever(id: string | null, signer: ClientModeSigner | null): Promise<void> {
  let delete_auths: SignedNostrEvent[] = []
  let before: string | undefined
  const kept: string[] = []
  for (;;) {
    try {
      const request = { delete_auths, before, skip: kept }
      const { data } = await (id ? emailAPI.deleteForever(id, request) : emailAPI.emptyTrash(request))
      kept.push(...data.kept)
      // The server empties Trash in batches. Each one removes or keeps some,
      // so this ends; mail deleted after `before` is not part of it.
      if (data.remaining > 0 && (data.deleted > 0 || data.kept.length > 0)) {
        delete_auths = []
        before = data.before
        continue
      }
      if (kept.length > 0) {
        const what = kept.length === 1 ? '1 message is' : `${kept.length} messages are`
        throw new Error(`${what} still in Trash, because the stored files could not be deleted. Please try again later.`)
      }
      return
    } catch (err) {
      const answer = isAxiosError(err) ? (err.response?.data as { code?: string; hashes?: string[]; before?: string } | undefined) : undefined
      if (answer?.code !== 'FILES_NEED_SIGNATURE' || !answer.hashes || delete_auths.length > 0) throw err
      if (!signer) throw new Error('Connect your signer first: only you can delete the files that belong to these messages.')
      const signed: SignedNostrEvent[] = []
      for (const hash of answer.hashes) signed.push(await signer.signEvent(deleteAuth(hash)))
      delete_auths = signed
      if (!id) before ??= answer.before
    }
  }
}

/** What to tell the user about a failed attempt; null when it did not fail. */
export function failureText(error: unknown): string | null {
  if (!error) return null
  return error instanceof Error && !isAxiosError(error) ? error.message : 'That did not work. Please try again.'
}

/** One event per file: the file server reads only the last file an event names. */
function deleteAuth(hash: string) {
  const now = Math.floor(Date.now() / 1000)
  return {
    kind: 24242,
    created_at: now,
    tags: [
      ['t', 'delete'],
      ['x', hash],
      ['expiration', String(now + AUTH_TTL_SECONDS)],
    ],
    content: 'delete blob',
  }
}
