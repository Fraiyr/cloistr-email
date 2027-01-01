import { useEffect, useMemo, useRef, useState } from 'react'
import { useParams, useNavigate } from 'react-router-dom'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { emailAPI, threadAPI, type ThreadMessage } from '../lib/api'
import AttachmentList from '../components/AttachmentList'
import DeliveryStatus from '../components/DeliveryStatus'
import MessageBody from '../components/MessageBody'
import UndoToast from '../components/UndoToast'
import { clientModeSigner } from '../lib/client-signer'
import { messageText, replyRecipients } from '../lib/email-compose'
import { openMessage } from '../lib/open-message'
import { cachedProtectedSubject } from '../lib/protected-headers'
import { useNostrAuth } from '@cloistr/auth'
import { SenderCheckBadge } from '../lib/sender-check'

const ENCRYPTED_PLACEHOLDER = 'Encrypted message'

function firstLine(body: string | undefined): string {
  if (!body) return ''
  const line = body.split('\n').find((l) => l.trim() !== '') ?? ''
  return line.length > 140 ? line.slice(0, 140) + '…' : line
}

const received = (m: ThreadMessage) => m.direction === 'received'
const notDraft = (m: ThreadMessage) => m.direction !== 'draft'

/** Drafts are kept when a conversation is deleted, unless it holds nothing else. */
const deletable = (messages: ThreadMessage[]) => (messages.some(notDraft) ? messages.filter(notDraft) : messages)

/** The delete question: how much goes, and whose, as anybody can join a conversation. */
function deleteQuestion(messages: ThreadMessage[]): string {
  const going = deletable(messages)
  if (!going.some(notDraft)) return 'Delete this unfinished draft? This cannot be undone.'
  const people = [...new Map(going.map((m) => [m.from.toLowerCase(), m.from])).values()]
  const shown = people.slice(0, 5).join(', ') + (people.length > 5 ? ` and ${people.length - 5} more` : '')
  const count = going.length === 1 ? '1 message' : `${going.length} messages`
  const kept = going.length < messages.length ? ' Your unfinished draft is kept.' : ''
  return `Delete ${count} from ${people.length === 1 ? '1 person' : `${people.length} people`} (${shown})?${kept}`
}

export default function ConversationPage() {
  const { threadId } = useParams<{ threadId: string }>()
  const navigate = useNavigate()
  const queryClient = useQueryClient()

  const [showUndo, setShowUndo] = useState(false)
  const [expanded, setExpanded] = useState<Set<string>>(new Set())
  const [expandAll, setExpandAll] = useState(false)
  const [decrypted, setDecrypted] = useState<Record<string, { body: string; subject?: string }>>({})
  const [decrypting, setDecrypting] = useState<Record<string, boolean>>({})
  const [decryptError, setDecryptError] = useState<Record<string, string>>({})

  const { signer: sessionSigner } = useNostrAuth()
  const cmSigner = clientModeSigner(sessionSigner)
  const hasNip44 = cmSigner !== null

  const openedThread = useRef<string | null>(null)
  const { data: response, isLoading, error } = useQuery({
    queryKey: ['thread', threadId],
    // Opening marks the messages read. Later refreshes only look, or they would
    // undo "Mark unread" and mark mail read that the user has not seen arrive.
    queryFn: async () => {
      if (!threadId) throw new Error('No thread id')
      if (openedThread.current === threadId) return threadAPI.peek(threadId)
      const res = await threadAPI.get(threadId)
      openedThread.current = threadId
      return res
    },
    enabled: !!threadId,
  })

  const messages = useMemo(() => response?.data?.messages ?? [], [response])

  // GET /email/thread/{id} marks received messages read server-side (R26).
  // Refresh the cached Inbox so it stops showing this conversation unread.
  useEffect(() => {
    if (messages.length > 0) queryClient.invalidateQueries({ queryKey: ['emails'] })
  }, [messages.length, queryClient])

  const newest = messages[messages.length - 1]
  // A reply answers the newest message somebody else wrote. Compose works out
  // the recipients, and what of it must stay encrypted.
  const newestFirst = [...messages].reverse()
  const answered = newestFirst.find(received) ?? newestFirst.find(notDraft) ?? newest
  const anyUnread = messages.some((m) => received(m) && !m.read_at)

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

  // Deletes the whole conversation at once (moves every message to Trash).
  // Stays on the page; the Undo toast decides when to leave.
  const deleteMutation = useMutation({
    // Only what the user was asked about: a message may arrive meanwhile.
    mutationFn: (ids: string[]) => (threadId ? threadAPI.delete(threadId, ids) : Promise.reject('No thread id')),
    onSuccess: ({ data }) => {
      queryClient.invalidateQueries({ queryKey: ['emails'] })
      if (data.remaining > 0) queryClient.invalidateQueries({ queryKey: ['thread', threadId] })
      // A draft does not go to Trash, so there is nothing to undo.
      if (messages.some(notDraft)) setShowUndo(true)
      else navigate('/inbox')
    },
  })

  // Trash lists messages singly, so each one deleted is restored by itself.
  const undoMutation = useMutation({
    mutationFn: (ids: string[]) => Promise.all(ids.map((id) => emailAPI.restore(id))),
    onSettled: () => {
      queryClient.invalidateQueries({ queryKey: ['emails'] })
      queryClient.invalidateQueries({ queryKey: ['thread', threadId] })
      setShowUndo(false)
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
    setDecryptError(({ [msg.id]: _, ...rest }) => rest)
    try {
      const opened = await openMessage(msg, cmSigner)
      setDecrypted((p) => ({ ...p, [msg.id]: opened }))
    } catch (err) {
      setDecryptError((p) => ({ ...p, [msg.id]: err instanceof Error ? err.message : 'Decryption failed' }))
    } finally {
      setDecrypting((p) => ({ ...p, [msg.id]: false }))
    }
  }

  const failed = [
    readMutation.isError && `Could not mark the conversation ${readMutation.variables ? 'read' : 'unread'}.`,
    archiveMutation.isError && 'Could not archive the conversation.',
    deleteMutation.isError && 'Could not delete the conversation.',
    undoMutation.isError && 'Could not bring every message back; the rest are in Trash.',
  ].filter(Boolean)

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
          onClick={() => readMutation.mutate(anyUnread)}
          disabled={readMutation.isPending}
          className="min-h-[44px] px-3 py-2 text-sm text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition"
        >
          {anyUnread ? 'Mark read' : 'Mark unread'}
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
            if (confirm(deleteQuestion(messages))) deleteMutation.mutate(deletable(messages).map((m) => m.id))
          }}
          disabled={deleteMutation.isPending}
          className="min-h-[44px] px-3 py-2 text-sm text-cloistr-error border border-cloistr-error/30 rounded-lg hover:bg-cloistr-error/5 disabled:opacity-50 transition"
        >
          Delete
        </button>
      </div>

      {failed.length > 0 && (
        <div role="alert" className="mx-4 mt-2 p-3 bg-cloistr-error/10 border border-cloistr-error/40 text-cloistr-error rounded-lg text-sm">
          {failed.join(' ')} Please try again.
        </div>
      )}

      {deleteMutation.isSuccess && deleteMutation.data.data.remaining > 0 && (
        <div role="status" className="mx-4 mt-2 p-3 bg-cloistr-warning/10 border border-cloistr-warning/40 rounded-lg text-sm">
          A new message arrived in this conversation, so it was not deleted. The messages you saw before are gone.
        </div>
      )}

      {showUndo && (
        <UndoToast
          message="Moved to Trash"
          onUndo={() => {
            const ids = deleteMutation.variables ?? []
            deleteMutation.reset()
            undoMutation.mutate(ids)
          }}
          onDismiss={() => {
            setShowUndo(false)
            if (deleteMutation.data?.data.remaining === 0) navigate('/inbox')
          }}
        />
      )}

      <div className="p-4 space-y-2">
        <h1 className="text-xl md:text-2xl font-bold mb-2 break-words">
          {decrypted[newest.id]?.subject ?? cachedProtectedSubject(newest.id) ?? newest.subject}
        </h1>

        {messages.map((msg, i) => {
          const isNewest = i === messages.length - 1
          const open = isExpanded(msg, isNewest)
          const body = decrypted[msg.id]?.body ?? messageText(msg)
          const subject = decrypted[msg.id]?.subject ?? cachedProtectedSubject(msg.id) ?? msg.subject
          const needsDecryption = msg.requires_client_decryption && !decrypted[msg.id]

          return (
            <div key={msg.id} className="bg-cloistr-bg rounded-lg shadow p-3 md:p-4">
              {/* Collapsed / header line — full address always shown (never
                  only a display name — design: "Strangers placed in a
                  conversation"). */}
              <button
                onClick={() => toggleExpand(msg.id)}
                className="w-full min-h-[44px] flex flex-wrap items-center gap-x-2 gap-y-1 text-left"
                aria-expanded={open}
              >
                <span className="font-medium text-sm break-all">{msg.from}</span>
                <span className="text-xs text-cloistr-text-muted flex-shrink-0">
                  {new Date(msg.created_at).toLocaleString()}
                </span>
                {msg.nostr_verified && (
                  <span className="text-xs text-cloistr-info" title="Verified sender">✓ Verified sender</span>
                )}
                {received(msg) && <SenderCheckBadge senderCheck={msg.sender_check} address={msg.from} />}
                {msg.new_participant && (
                  <span
                    className="text-xs px-1.5 py-0.5 rounded bg-cloistr-warning/10 text-cloistr-warning break-all"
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
                  <DeliveryStatus of={msg.not_delivered} />

                  {needsDecryption && (
                    <div className="mb-3 p-3 bg-cloistr-warning/5 border border-cloistr-warning/20 rounded-lg text-sm">
                      <p className="text-cloistr-warning mb-2">This message is encrypted.</p>
                      {decryptError[msg.id] && (
                        <div className="mb-2 text-cloistr-error">{decryptError[msg.id]}</div>
                      )}
                      <button
                        onClick={() => handleDecrypt(msg)}
                        disabled={!hasNip44 || decrypting[msg.id]}
                        className="min-h-[44px] px-4 py-2 bg-cloistr-primary text-white rounded-lg hover:bg-cloistr-primary-hover disabled:opacity-50 transition text-sm"
                      >
                        {decrypting[msg.id] ? 'Decrypting…' : !hasNip44 ? 'Your signer cannot decrypt' : 'Decrypt message'}
                      </button>
                    </div>
                  )}

                  {!needsDecryption && (
                    <MessageBody text={body} html={msg.is_encrypted ? null : msg.html_body} />
                  )}

                  {msg.attachments && msg.attachments.length > 0 && (
                    <div className="mt-3">
                      <AttachmentList emailId={msg.id} attachments={msg.attachments} signer={cmSigner} />
                    </div>
                  )}

                  {msg.labels && msg.labels.length > 0 && (
                    <div className="flex gap-1 flex-wrap mt-2">
                      {msg.labels.map((l) => (
                        <span key={l} className="px-1.5 py-0 text-xs bg-cloistr-primary/10 text-cloistr-primary rounded">
                          {l}
                        </span>
                      ))}
                    </div>
                  )}

                  <button
                    onClick={() => navigate(`/compose?forward=${msg.id}`)}
                    aria-label={`Forward message from ${msg.from}`}
                    className="mt-3 min-h-[44px] px-4 py-2 text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition text-sm"
                  >
                    Forward
                  </button>
                </div>
              )}
            </div>
          )
        })}
      </div>

      {/* Replies are written in Compose, the one place that decides how a reply
          to encrypted mail may be sent, and that keeps unfinished text. */}
      <div className="p-4 border-t flex items-center gap-2 flex-wrap">
        <button
          onClick={() => navigate(`/compose?reply=${answered.id}`)}
          className="min-h-[44px] max-w-full px-4 py-2 bg-cloistr-primary text-white rounded-lg hover:bg-cloistr-primary-hover transition text-sm break-all"
        >
          Reply to {replyRecipients({ ...answered, own_addresses: response?.data?.own_addresses }, false).to}
        </button>
        {answered.new_participant && (
          <span className="text-xs px-1.5 py-0.5 rounded bg-cloistr-warning/10 text-cloistr-warning">New in this conversation</span>
        )}
        <button
          onClick={() => navigate(`/compose?reply=${answered.id}&all=1`)}
          className="min-h-[44px] px-4 py-2 text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition text-sm"
        >
          Reply all
        </button>
      </div>
    </div>
  )
}
