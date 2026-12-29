import { useState } from 'react'
import { emailAPI, type Attachment } from '../lib/api'
import { decryptAttachment } from '../lib/attachment-crypto'
import { saveFile } from '../lib/save-file'
import type { clientModeSigner } from '../lib/client-signer'

interface Props {
  emailId: string
  attachments: Attachment[]
  signer: ReturnType<typeof clientModeSigner>
}

/** A message's files. Every press of Download ends in a file or a reason. */
export default function AttachmentList({ emailId, attachments, signer }: Props) {
  const [busy, setBusy] = useState<Record<string, boolean>>({})
  const [errors, setErrors] = useState<Record<string, string>>({})

  const download = async (attachmentId: string, filename: string) => {
    setBusy((b) => ({ ...b, [attachmentId]: true }))
    setErrors(({ [attachmentId]: _, ...rest }) => rest)
    try {
      const { data: att } = await emailAPI.getAttachment(emailId, attachmentId)
      if (att.requires_client_decryption && att.ciphertext) {
        // Encrypted for the reader's key: the real name and type are inside.
        if (!signer) throw new Reason('Your signer cannot decrypt this file.')
        const opened = await decryptAttachment(att.ciphertext, signer).catch(() => {
          throw new Reason('This file could not be decrypted with your key.')
        })
        saveFile(opened.data_base64, opened.content_type, opened.filename)
      } else if (att.data_base64 !== undefined) {
        saveFile(att.data_base64, att.content_type, filename)
      } else {
        throw new Reason('The server sent no content for this file.')
      }
    } catch (err) {
      const message = err instanceof Reason ? err.message : 'Download failed. Check your connection and try again.'
      setErrors((e) => ({ ...e, [attachmentId]: message }))
    } finally {
      setBusy((b) => ({ ...b, [attachmentId]: false }))
    }
  }

  return (
    <div className="mb-6">
      <h3 className="text-sm font-semibold text-cloistr-text mb-2">Attachments ({attachments.length})</h3>
      <div className="flex flex-wrap gap-2">
        {attachments.map((att) => (
          <div
            key={att.attachment_id}
            className="flex items-center gap-2 px-3 py-2 bg-cloistr-bg-elevated border border-cloistr-border rounded-lg text-sm"
          >
            <span className="text-lg leading-none" aria-hidden="true">📎</span>
            <div className="min-w-0 max-w-[260px]">
              <div className="font-medium truncate max-w-[160px]">{att.filename}</div>
              {att.missing ? (
                <div className="text-xs text-cloistr-text">
                  This file could not be saved and is missing. If someone sent it to you, ask them to send it again.
                </div>
              ) : att.content_type && (
                <div className="text-xs text-cloistr-text-muted">{att.content_type}</div>
              )}
              <div role="status" className="text-xs text-cloistr-text">
                {busy[att.attachment_id] ? 'Downloading…' : ''}
              </div>
              {errors[att.attachment_id] && (
                <div role="alert" className="text-xs text-red-400">{errors[att.attachment_id]}</div>
              )}
            </div>
            {!att.missing && (
              <button
                onClick={() => download(att.attachment_id, att.filename)}
                disabled={busy[att.attachment_id]}
                className="min-h-[44px] min-w-[44px] flex items-center justify-center text-cloistr-primary hover:text-cloistr-primary-hover transition disabled:opacity-50"
                aria-label={`Download ${att.filename}`}
                title="Download"
              >
                {busy[att.attachment_id] ? '…' : '⬇'}
              </button>
            )}
          </div>
        ))}
      </div>
    </div>
  )
}

/** An error whose text is meant for the reader. */
class Reason extends Error {}
