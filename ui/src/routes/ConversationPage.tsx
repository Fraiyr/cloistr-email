import { useEffect, useMemo, useState } from 'react'
import { useParams, useNavigate } from 'react-router-dom'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { emailAPI, threadAPI, keyAPI, encryptionAPI, addressAPI, type ThreadMessage, type SendEmailRequest } from '../lib/api'
import { openClientBody } from '../lib/body-crypto'
import { clientModeSigner } from '../lib/client-signer'
import { useNostrAuth } from '@cloistr/auth'
import { parseProtectedHeaders } from '../lib/protected-headers'
import {
  quoteBody,
  replySubject,
  normalizeMessageId,
  buildReferencesChain,
  buildClientModeSend,
  resolveClientRecipients,
  RecipientKeyError,
  isEncryptionRefusal,
} from '../lib/email-compose'
import type { EncryptionMode } from '../lib/nostr'
import { SenderCheckBadge } from '../lib/sender-check'

const ENCRYPTED_PLACEHOLDER = 'Encrypted message'

function firstLine(body: string | undefined): string {
  if (!body) return ''
  const line = body.split('\n').find((l) => l.trim() !== '') ?? ''
  return line.length > 140 ? line.slice(0, 140) + '…' : line
}

/** Every address on a message: From, To, and Cc, lower-cased. */
function addressesOf(msg: ThreadMessage): string[] {
  return [msg.from, ...msg.to, ...(msg.cc ?? [])].filter(Boolean).map((a) => a.toLowerCase())
}

type ReplyMode = 'reply' | 'reply-all'

export default function ConversationPage() {
  const { threadId } = useParams<{ threadId: string }>()
  const navigate = useNavigate()
  const queryClient = useQueryClient()

  const [expanded, setExpanded] = useState<Set<string>>(new Set())
  const [expandAll, setExpandAll] = useState(false)
  const [decrypted, setDecrypted] = useState<Record<string, { body: string; subject?: string }>>({})
  const [decrypting, setDecrypting] = useState<Record<string, boolean>>({})
  const [decryptError, setDecryptError] = useState<Record<string, string>>({})

  // Reply box state
  const [replyMode, setReplyMode] = useState<ReplyMode | null>(null)
  const [replyBody, setReplyBody] = useState('')
  const [replyEncryptionMode, setReplyEncryptionMode] = useState<EncryptionMode>('none')

  const { signer: sessionSigner } = useNostrAuth()
  const cmSigner = clientModeSigner(sessionSigner)
  const hasNip44 = cmSigner !== null

  const { data: response, isLoading, error } = useQuery({
    queryKey: ['thread', threadId],
    queryFn: () => (threadId ? threadAPI.get(threadId) : Promise.reject('No thread id')),
    enabled: !!threadId,
  })

  const messages = useMemo(() => response?.data?.messages ?? [], [response])

  // GET /email/thread/{id} marks received messages read server-side (R26).
  // Refresh the cached Inbox so it stops showing this conversation unread.
  useEffect(() => {
    if (messages.length > 0) queryClient.invalidateQueries({ queryKey: ['emails'] })
  }, [messages.length, queryClient])

  const { data: capResponse } = useQuery({
    queryKey: ['encryption-capabilities'],
    queryFn: () => encryptionAPI.getCapabilities(),
  })

  const { data: ownAddressResponse } = useQuery({
    queryKey: ['own-address'],
    queryFn: () => addressAPI.get(),
  })
  const ownAddress = (ownAddressResponse?.data?.email || '').toLowerCase()

  const parent = messages[messages.length - 1]

  const readMutation = useMutation({
    mutationFn: (read: boolean) =>
      threadId ? (read ? threadAPI.markRead(threadId) : threadAPI.markUnread(threadId)) : Promise.reject('No thread id'),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['thread', threadId] })
      queryClient.invalidateQueries({ queryKey: ['emails'] })
    },
  })

  const archiveMutation = useMutation({
    mutationFn: () => (threadId ? threadAPI.archive(threadId) : Promise.reject('No thread id')),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['emails'] })
      navigate('/inbox')
    },
  })

  const deleteMutation = useMutation({
    mutationFn: () => (threadId ? threadAPI.delete(threadId) : Promise.reject('No thread id')),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['emails'] })
      navigate('/inbox')
    },
  })

  const toggleExpand = (id: string) => {
    setExpanded((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  const isExpanded = (msg: ThreadMessage, isNewest: boolean) => expandAll || isNewest || expanded.has(msg.id)

  const handleDecrypt = async (msg: ThreadMessage) => {
    if (!msg.encrypted_body || !msg.sender_pubkey || !cmSigner) {
      setDecryptError((p) => ({ ...p, [msg.id]: 'Cannot decrypt: missing key material or signer' }))
      return
    }
    setDecrypting((p) => ({ ...p, [msg.id]: true }))
    try {
      // Same decryption path as EmailPage (lib/body-crypto openClientBody):
      // not duplicated here, only called again.
      const plaintext = await openClientBody(msg.encrypted_body, msg.sender_pubkey, cmSigner, cmSigner.nip44Decrypt)
      const opened = parseProtectedHeaders(plaintext)
      setDecrypted((p) => ({ ...p, [msg.id]: { body: opened.body, subject: opened.subject } }))
    } catch (err) {
      setDecryptError((p) => ({ ...p, [msg.id]: err instanceof Error ? err.message : 'Decryption failed' }))
    } finally {
      setDecrypting((p) => ({ ...p, [msg.id]: false }))
    }
  }

  const startReply = (mode: ReplyMode) => {
    setReplyMode(mode)
    if (!parent) return
    const date = new Date(parent.created_at).toLocaleString()
    const body = decrypted[parent.id]?.body ?? parent.body
    setReplyBody(body ? quoteBody(parent.from, date, body) : '')
    setReplyEncryptionMode(preferredReplyMode(capResponse?.data?.preferred_mode))
  }

  // Reply: To = parent's sender. Reply all: To = parent's sender, Cc = the
  // parent's other recipients minus the user's own address and the sender
  // (design: "Replies" > Reply all).
  const replyTo = parent ? [parent.from] : []
  const replyCc = useMemo(() => {
    if (!parent || replyMode !== 'reply-all') return []
    const others = [...parent.to, ...(parent.cc ?? [])]
    const seen = new Set<string>()
    const out: string[] = []
    for (const addr of others) {
      const lower = addr.toLowerCase()
      if (lower === ownAddress || lower === parent.from.toLowerCase() || seen.has(lower)) continue
      seen.add(lower)
      out.push(addr)
    }
    return out
  }, [parent, replyMode, ownAddress])

  const sendReplyMutation = useMutation({
    mutationFn: async (opts?: { withoutEncryption?: boolean }) => {
      if (!parent) throw new Error('No message to reply to')
      const mode: EncryptionMode = opts?.withoutEncryption ? 'none' : replyEncryptionMode
      const subject = replySubject(parent.subject)
      const inReplyTo = parent.message_id ? normalizeMessageId(parent.message_id) : undefined
      const references = buildReferencesChain(parent.references, parent.message_id)

      let sendRequest: SendEmailRequest = {
        to: replyTo,
        ...(replyCc.length > 0 ? { cc: replyCc } : {}),
        subject,
        body: replyBody,
        encryption_mode: mode,
        ...(inReplyTo ? { in_reply_to: inReplyTo, references } : {}),
      }

      if (mode !== 'none') {
        const all = [...replyTo, ...replyCc]
        const recipients = await resolveClientRecipients(all, {}, async (email) => {
          const res = await keyAPI.discover(email)
          return res.data.found && res.data.pubkey ? res.data.pubkey : null
        })
        if (mode === 'client') {
          if (!cmSigner) throw new Error('Cannot encrypt: your signer does not support NIP-44')
          sendRequest = {
            ...sendRequest,
            ...(await buildClientModeSend({ subject, body: replyBody, attachments: [] }, recipients, cmSigner)),
          }
        } else {
          sendRequest.recipient_pubkeys = recipients
        }
      }

      return emailAPI.send(sendRequest)
    },
    onSuccess: (res) => {
      if (res.data.status === 'sent') {
        setReplyMode(null)
        setReplyBody('')
        queryClient.invalidateQueries({ queryKey: ['thread', threadId] })
        queryClient.invalidateQueries({ queryKey: ['emails'] })
      }
    },
  })

  const refusedForEncryption = sendReplyMutation.isError && isEncryptionRefusal(sendReplyMutation.error)

  if (isLoading) {
    return <div className="p-4 text-sm text-cloistr-text-muted">Loading conversation…</div>
  }

  if (error || messages.length === 0) {
    return (
      <div className="p-4">
        <div className="bg-cloistr-error/10 border border-cloistr-error/40 text-cloistr-error rounded-lg p-4 text-sm">
          Conversation not found
        </div>
        <button
          onClick={() => navigate('/inbox')}
          className="mt-4 min-h-[44px] px-4 py-2 text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover text-sm"
        >
          Back to Inbox
        </button>
      </div>
    )
  }

  return (
    <div className="flex flex-col min-h-0 overflow-y-auto">
      {/* Back + actions bar */}
      <div className="flex items-center gap-2 px-4 py-2 border-b flex-wrap">
        <button
          onClick={() => navigate('/inbox')}
          className="min-h-[44px] min-w-[44px] flex items-center gap-1 px-3 py-2 text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition text-sm"
        >
          ← Back
        </button>
        <button
          onClick={() => setExpandAll((v) => !v)}
          className="min-h-[44px] px-3 py-2 text-sm text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition"
        >
          {expandAll ? 'Collapse all' : 'Expand all'}
        </button>
        <button
          onClick={() => readMutation.mutate(messages.some((m) => !m.read_at))}
          disabled={readMutation.isPending}
          className="min-h-[44px] px-3 py-2 text-sm text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition"
        >
          {messages.some((m) => !m.read_at) ? 'Mark read' : 'Mark unread'}
        </button>
        <button
          onClick={() => archiveMutation.mutate()}
          disabled={archiveMutation.isPending}
          className="min-h-[44px] px-3 py-2 text-sm text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover disabled:opacity-50 transition"
        >
          Archive
        </button>
        <button
          onClick={() => {
            if (confirm('Delete this entire conversation?')) deleteMutation.mutate()
          }}
          disabled={deleteMutation.isPending}
          className="min-h-[44px] px-3 py-2 text-sm text-cloistr-error border border-cloistr-error/30 rounded-lg hover:bg-cloistr-error/5 disabled:opacity-50 transition"
        >
          Delete
        </button>
      </div>

      <div className="p-4 space-y-2">
        <h1 className="text-xl md:text-2xl font-bold mb-2 break-words">{parent?.subject}</h1>

        {messages.map((msg, i) => {
          const isNewest = i === messages.length - 1
          const open = isExpanded(msg, isNewest)
          const body = decrypted[msg.id]?.body ?? msg.body
          const subject = decrypted[msg.id]?.subject ?? msg.subject
          const needsDecryption = msg.requires_client_decryption && !decrypted[msg.id]
          const senders = addressesOf(msg)

          return (
            <div key={msg.id} className="bg-cloistr-bg rounded-lg shadow p-3 md:p-4">
              {/* Collapsed / header line — full address always shown (never
                  only a display name — design: "Strangers placed in a
                  conversation"). */}
              <button
                onClick={() => toggleExpand(msg.id)}
                className="w-full min-h-[44px] flex items-center gap-2 text-left"
                aria-expanded={open}
              >
                <span className="font-medium text-sm break-all">{msg.from}</span>
                <span className="text-xs text-cloistr-text-muted flex-shrink-0">
                  {new Date(msg.created_at).toLocaleString()}
                </span>
                {msg.nostr_verified && (
                  <span className="text-xs text-cloistr-info" title="Verified sender">✓ Verified sender</span>
                )}
                <SenderCheckBadge senderCheck={msg.sender_check} address={msg.from} />
                {msg.new_participant && (
                  <span
                    className="text-xs px-1.5 py-0.5 rounded bg-cloistr-warning/10 text-cloistr-warning"
                    title={`New in this conversation: ${msg.from}`}
                  >
                    New in this conversation: {msg.from}
                  </span>
                )}
                <span className="flex-1" />
                <span className="text-xs text-cloistr-text-muted">{open ? '▾' : '▸'}</span>
              </button>

              {!open && (
                <p className="text-sm text-cloistr-text-muted truncate mt-1">
                  {needsDecryption ? ENCRYPTED_PLACEHOLDER : firstLine(body)}
                </p>
              )}

              {open && (
                <div className="mt-2">
                  <div className="text-xs text-cloistr-text-muted mb-2 break-all">
                    To: {msg.to.join(', ')}
                    {msg.cc && msg.cc.length > 0 && <> · Cc: {msg.cc.join(', ')}</>}
                  </div>
                  <h2 className="text-sm font-semibold mb-2 break-words">{subject}</h2>

                  {needsDecryption && (
                    <div className="mb-3 p-3 bg-cloistr-warning/5 border border-cloistr-warning/20 rounded-lg text-sm">
                      <p className="text-cloistr-warning mb-2">This message is encrypted.</p>
                      {decryptError[msg.id] && (
                        <div className="mb-2 text-cloistr-error">{decryptError[msg.id]}</div>
                      )}
                      <button
                        onClick={() => handleDecrypt(msg)}
                        disabled={!hasNip44 || decrypting[msg.id]}
                        className="min-h-[44px] px-4 py-2 bg-cloistr-warning text-white rounded-lg disabled:opacity-50 transition text-sm"
                      >
                        {decrypting[msg.id] ? 'Decrypting…' : !hasNip44 ? 'NIP-44 not supported' : 'Decrypt message'}
                      </button>
                    </div>
                  )}

                  {!needsDecryption && (
                    <div className="prose max-w-none whitespace-pre-wrap font-mono text-sm bg-cloistr-bg-elevated p-3 rounded-lg overflow-x-auto">
                      {body || '[No message body]'}
                    </div>
                  )}

                  {senders.length > 0 && msg.labels && msg.labels.length > 0 && (
                    <div className="flex gap-1 flex-wrap mt-2">
                      {msg.labels.map((l) => (
                        <span key={l} className="px-1.5 py-0 text-xs bg-cloistr-primary/10 text-cloistr-primary rounded">
                          {l}
                        </span>
                      ))}
                    </div>
                  )}
                </div>
              )}
            </div>
          )
        })}
      </div>

      {/* Reply box (design: "UI") */}
      <div className="p-4 border-t">
        {replyMode === null ? (
          <div className="flex gap-2">
            <button
              onClick={() => startReply('reply')}
              className="min-h-[44px] px-4 py-2 bg-cloistr-primary text-white rounded-lg hover:bg-cloistr-primary-hover transition text-sm"
            >
              Reply
            </button>
            <button
              onClick={() => startReply('reply-all')}
              className="min-h-[44px] px-4 py-2 text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition text-sm"
            >
              Reply all
            </button>
            <button
              onClick={() => navigate(`/compose?reply=${parent?.id}`)}
              className="min-h-[44px] px-4 py-2 text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition text-sm"
            >
              Expand to full Compose
            </button>
          </div>
        ) : (
          <div className="bg-cloistr-bg-elevated rounded-lg p-3 md:p-4">
            <div className="text-xs text-cloistr-text-muted mb-2 break-all">
              To: {replyTo.join(', ')}
              {replyCc.length > 0 && <> · Cc: {replyCc.join(', ')}</>}
            </div>
            <textarea
              value={replyBody}
              onChange={(e) => setReplyBody(e.target.value)}
              rows={6}
              className="w-full px-3 py-2 border border-cloistr-border rounded-lg focus:ring-2 focus:ring-cloistr-primary focus:border-cloistr-primary font-mono text-sm"
            />
            <div className="mt-2 flex items-center gap-2 flex-wrap text-sm">
              <label className="flex items-center gap-1">
                <input
                  type="radio"
                  checked={replyEncryptionMode === 'none'}
                  onChange={() => setReplyEncryptionMode('none')}
                />
                No encryption
              </label>
              <label className="flex items-center gap-1">
                <input
                  type="radio"
                  checked={replyEncryptionMode === 'server'}
                  onChange={() => setReplyEncryptionMode('server')}
                />
                Server-side
              </label>
              <label className={`flex items-center gap-1 ${hasNip44 ? '' : 'opacity-50'}`}>
                <input
                  type="radio"
                  checked={replyEncryptionMode === 'client'}
                  disabled={!hasNip44}
                  onChange={() => setReplyEncryptionMode('client')}
                />
                Client-side
              </label>
            </div>

            {sendReplyMutation.isError && (
              <div className="mt-2 p-3 bg-cloistr-error/10 border border-cloistr-error/40 text-cloistr-error rounded-lg text-sm">
                {sendReplyMutation.error instanceof Error ? sendReplyMutation.error.message : 'Error sending reply'}
                {refusedForEncryption && (
                  <div className="mt-2">
                    <button
                      onClick={() => sendReplyMutation.mutate({ withoutEncryption: true })}
                      className="min-h-[44px] px-3 py-2 border border-cloistr-border rounded-lg text-sm"
                    >
                      Send without encryption
                    </button>
                  </div>
                )}
              </div>
            )}

            <div className="mt-3 flex items-center gap-2">
              <button
                onClick={() => sendReplyMutation.mutate(undefined)}
                disabled={sendReplyMutation.isPending || !replyBody}
                className="min-h-[44px] px-6 py-2 bg-cloistr-primary text-white font-medium rounded-lg hover:bg-cloistr-primary-hover disabled:opacity-50 transition text-sm"
              >
                {sendReplyMutation.isPending ? 'Sending…' : 'Send'}
              </button>
              <button
                onClick={() => setReplyMode(null)}
                className="min-h-[44px] px-4 py-2 text-cloistr-text-muted hover:text-cloistr-text text-sm"
              >
                Cancel
              </button>
            </div>
          </div>
        )}
      </div>
    </div>
  )
}

/** Mirrors ComposePage's preferredComposeMode: 'e2e' and 'client' both mean client-side. */
function preferredReplyMode(pref: string | undefined): EncryptionMode {
  if (pref === 'e2e' || pref === 'client') return 'client'
  if (pref === 'server') return 'server'
  return 'none'
}
