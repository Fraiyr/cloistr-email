/**
 * open-message.ts
 *
 * Opens a client-encrypted message, or one of its files, in the browser.
 */
import { emailAPI, type Attachment, type AttachmentRequest, type Email } from './api'
import { decryptAttachment } from './attachment-crypto'
import { openClientBody } from './body-crypto'
import type { ClientModeSigner } from './client-signer'
import { cacheProtectedSubject, parseProtectedHeaders } from './protected-headers'

export interface OpenedMessage {
  body: string
  /** The real subject, when the message carried one inside. */
  subject?: string
}

/** What opening needs: a message from the message page or a conversation. */
type Encrypted = Pick<Email, 'id' | 'encrypted_body' | 'sender_pubkey'>

/** An error whose text is meant for the reader. */
export class ReaderError extends Error {}

// Text opened since the page loaded, so a reply can quote it. Memory only: it
// is never written to storage and goes with the tab.
const opened = new Map<string, OpenedMessage>()

export function openedMessage(emailId: string): OpenedMessage | undefined {
  return opened.get(emailId)
}

/** Decrypts a message with the user's signer, or throws. */
export async function openMessage(email: Encrypted, signer: ClientModeSigner): Promise<OpenedMessage> {
  const known = opened.get(email.id)
  if (known) return known
  if (!email.encrypted_body || !email.sender_pubkey) throw new Error('Missing encrypted body or sender pubkey')
  // Opens both the envelope format and older NIP-44-to-recipient bodies.
  const plaintext = await openClientBody(email.encrypted_body, email.sender_pubkey, signer, signer.nip44Decrypt)
  const message = parseProtectedHeaders(plaintext)
  if (message.subject !== undefined) cacheProtectedSubject(email.id, message.subject)
  opened.set(email.id, message)
  return message
}

/** Fetches one file of a message, decrypted. Throws ReaderError with a reason. */
export async function fetchAttachment(
  emailId: string,
  att: Pick<Attachment, 'attachment_id' | 'filename'>,
  signer: ClientModeSigner | null,
): Promise<AttachmentRequest> {
  const { data } = await emailAPI.getAttachment(emailId, att.attachment_id)
  if (data.requires_client_decryption && data.ciphertext) {
    // Encrypted for the reader's key: the real name and type are inside.
    if (!signer) throw new ReaderError('Your signer cannot decrypt this file.')
    const file = await decryptAttachment(data.ciphertext, signer).catch(() => {
      throw new ReaderError('This file could not be decrypted with your key.')
    })
    return { filename: file.filename, content_type: file.content_type, data_base64: file.data_base64 }
  }
  if (data.data_base64 === undefined) throw new ReaderError('The server sent no content for this file.')
  return {
    filename: att.filename,
    content_type: data.content_type || 'application/octet-stream',
    data_base64: data.data_base64,
  }
}
