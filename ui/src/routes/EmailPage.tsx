import { useEffect, useState } from 'react'
import { useParams, useNavigate } from 'react-router-dom'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { emailAPI, threadAPI, type Email } from '../lib/api'
import UndoToast from '../components/UndoToast'
import ConfirmDialog from '../components/ConfirmDialog'
import { deleteForever, failureText } from '../lib/trash'
import { SenderCheckBadge } from '../lib/sender-check'
import { openMessage } from '../lib/open-message'
import { clientModeSigner } from '../lib/client-signer'
import AttachmentList from '../components/AttachmentList'
import DeliveryStatus from '../components/DeliveryStatus'
import { useNostrAuth } from '@cloistr/auth'
import { cachedProtectedSubject } from '../lib/protected-headers'
import {
  hasNostrExtension,
  truncatePubkey,
} from '../lib/nostr'

const STAR_LABEL = '\\Starred'

export default function EmailPage() {
  const { id } = useParams<{ id: string }>()
  const navigate = useNavigate()
  const queryClient = useQueryClient()

  const [decryptedBody, setDecryptedBody] = useState<string | null>(null)
  const [decryptedSubject, setDecryptedSubject] = useState<string | null>(null)
  const [isDecrypting, setIsDecrypting] = useState(false)
  const [decryptError, setDecryptError] = useState<string | null>(null)
  const [showHtml, setShowHtml] = useState(false)
  const [labelInput, setLabelInput] = useState('')
  const [showLabelInput, setShowLabelInput] = useState(false)
  const [showUndo, setShowUndo] = useState(false)
  const [confirmForever, setConfirmForever] = useState(false)

  const hasExtension = hasNostrExtension()
  const { signer: sessionSigner } = useNostrAuth()
  const cmSigner = clientModeSigner(sessionSigner)
  const hasNip44 = cmSigner !== null

  // Fetch email
  const { data: response, isLoading, error } = useQuery({
    queryKey: ['email', id],
    queryFn: () => (id ? emailAPI.get(id) : Promise.reject('No ID')),
  })

  // Delete mutation — moves to Trash at once; the Undo toast (not this
  // mutation's success handler) decides whether the user leaves the page.
  const deleteMutation = useMutation({
    mutationFn: () => (id ? emailAPI.delete(id) : Promise.reject('No ID')),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['emails'] })
      setShowUndo(true)
    },
  })

  // Restore mutation — both the Undo toast after Delete and the Trash
  // message page's own "Restore" button use this.
  const restoreMutation = useMutation({
    mutationFn: () => (id ? emailAPI.restore(id) : Promise.reject('No ID')),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['emails'] })
      queryClient.invalidateQueries({ queryKey: ['email', id] })
      setShowUndo(false)
    },
  })

  // Delete forever — only reachable from the confirmation dialog.
  const deleteForeverMutation = useMutation({
    mutationFn: () => (id ? deleteForever(id, cmSigner) : Promise.reject('No ID')),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['emails'] })
      setConfirmForever(false)
      navigate('/inbox?folder=trash')
    },
  })

  // Archive mutation
  const archiveMutation = useMutation({
    mutationFn: () => (id ? emailAPI.archive(id) : Promise.reject('No ID')),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['emails'] })
      navigate('/inbox')
    },
  })

  // Star mutation
  const starMutation = useMutation({
    mutationFn: ({ starred }: { starred: boolean }) =>
      id ? emailAPI.star(id, starred) : Promise.reject('No ID'),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['email', id] })
      queryClient.invalidateQueries({ queryKey: ['emails'] })
    },
  })

  // Mark read/unread mutation
  const readMutation = useMutation({
    mutationFn: ({ read }: { read: boolean }) =>
      id
        ? read ? emailAPI.markRead(id) : emailAPI.markUnread(id)
        : Promise.reject('No ID'),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['email', id] })
      queryClient.invalidateQueries({ queryKey: ['emails'] })
    },
  })

  // Add label mutation
  const addLabelMutation = useMutation({
    mutationFn: (label: string) =>
      id ? emailAPI.addLabel(id, label) : Promise.reject('No ID'),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['email', id] })
      setLabelInput('')
      setShowLabelInput(false)
    },
  })

  // Remove label mutation
  const removeLabelMutation = useMutation({
    mutationFn: (label: string) =>
      id ? emailAPI.removeLabel(id, label) : Promise.reject('No ID'),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['email', id] })
    },
  })

  const email = response?.data as Email | undefined

  // GET /email/{id} marks received mail read on the server. Refresh the
  // cached Inbox list and unread badge so they stop showing it as unread.
  const loadedId = email?.id
  useEffect(() => {
    if (loadedId) queryClient.invalidateQueries({ queryKey: ['emails'] })
  }, [loadedId, queryClient])

  // When this message has siblings, its conversation is the real page
  // (design: "`/emails/:id` keeps working and redirects to its conversation
  // when the message has more than one sibling"). GET /email/{id} does not
  // return thread_id yet (backend gap — see report); this is a no-op until
  // it does, and is exercised directly in EmailPage.conversation-redirect.test.tsx.
  const threadId = email?.thread_id
  useEffect(() => {
    if (!threadId) return
    let cancelled = false
    threadAPI
      .peek(threadId)
      .then((res) => {
        if (!cancelled && res.data.messages.length > 1) {
          navigate(`/conversations/${encodeURIComponent(threadId)}`, { replace: true })
        }
      })
      .catch(() => {
        // Thread lookup failed; stay on the single-message page.
      })
    return () => {
      cancelled = true
    }
  }, [threadId, navigate])

  const isStarred = email?.is_starred ||
    (email?.labels || []).includes(STAR_LABEL)
  const userLabels = (email?.labels || []).filter(l => l !== STAR_LABEL)

  // Handle client-side decryption
  const handleDecrypt = async () => {
    if (!email?.encrypted_body || !email?.sender_pubkey) {
      setDecryptError('Missing encrypted body or sender pubkey')
      return
    }
    if (!hasNip44) {
      setDecryptError('Your signer cannot decrypt messages')
      return
    }
    setIsDecrypting(true)
    setDecryptError(null)
    try {
      if (!cmSigner) throw new Error('Your signer cannot decrypt messages')
      const opened = await openMessage(email, cmSigner)
      setDecryptedBody(opened.body)
      if (opened.subject !== undefined) setDecryptedSubject(opened.subject)
    } catch (err) {
      console.error('Decryption error:', err)
      setDecryptError(err instanceof Error ? err.message : 'Decryption failed')
    } finally {
      setIsDecrypting(false)
    }
  }

  const handleDelete = () => {
    deleteMutation.mutate()
  }

  const handleAddLabel = (e: React.FormEvent) => {
    e.preventDefault()
    const label = labelInput.trim()
    if (label) addLabelMutation.mutate(label)
  }

  if (isLoading) {
    return (
      <div className="p-4">
        <div className="animate-pulse">
          <div className="h-7 bg-cloistr-bg-hover rounded w-1/3 mb-4"></div>
          <div className="h-4 bg-cloistr-bg-hover rounded w-1/4 mb-2"></div>
          <div className="h-4 bg-cloistr-bg-hover rounded w-1/4 mb-4"></div>
          <div className="h-32 bg-cloistr-bg-hover rounded"></div>
        </div>
      </div>
    )
  }

  if (error || !email) {
    return (
      <div className="p-4">
        <div className="bg-cloistr-error/10 border border-cloistr-error/40 text-cloistr-error rounded-lg p-4 text-sm">
          Email not found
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

  const displayBody = decryptedBody || email.body
  const needsDecryption = email.requires_client_decryption && !decryptedBody
  const canDecrypt = hasNip44 && email.encrypted_body && email.sender_pubkey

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

        {/* Star toggle */}
        <button
          onClick={() => starMutation.mutate({ starred: !isStarred })}
          disabled={starMutation.isPending}
          aria-label={isStarred ? 'Unstar' : 'Star'}
          className="min-h-[44px] min-w-[44px] flex items-center justify-center rounded-lg text-xl leading-none hover:bg-cloistr-bg-hover transition"
        >
          <span className={isStarred ? 'text-yellow-400' : 'text-cloistr-text-muted opacity-50'}>★</span>
        </button>

        {/* Mark read/unread */}
        {email.status !== 'deleted' && (
        <button
          onClick={() => readMutation.mutate({ read: !email.read_at })}
          disabled={readMutation.isPending}
          className="min-h-[44px] px-3 py-2 text-sm text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition"
        >
          {email.read_at ? 'Mark unread' : 'Mark read'}
        </button>
        )}

        <div className="flex-1" />

        {/* Thread link — shown when email is a reply */}
        {email.in_reply_to && (
          <span className="text-xs text-cloistr-text-muted truncate max-w-xs">
            Thread
          </span>
        )}
      </div>

      <div className="p-4">
        <div className="bg-cloistr-bg rounded-lg shadow p-4 md:p-6">
          {/* Subject */}
          <h1 className="text-xl md:text-2xl font-bold mb-4 break-words">{decryptedSubject ?? cachedProtectedSubject(email.id) ?? email.subject}</h1>

          {/* Email metadata */}
          <div className="border-b pb-4 mb-4">
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-1.5 text-sm">
              <div>
                <span className="text-cloistr-text-muted">From:</span>{' '}
                <span className="font-medium break-all">{email.from}</span>
              </div>
              <div>
                <span className="text-cloistr-text-muted">Date:</span>{' '}
                <span className="font-medium">
                  {new Date(email.created_at).toLocaleString()}
                </span>
              </div>
              <div>
                <span className="text-cloistr-text-muted">To:</span>{' '}
                <span className="font-medium break-all">
                  {Array.isArray(email.to) ? email.to.join(', ') : email.to}
                </span>
              </div>
              {(Array.isArray(email.cc) ? email.cc.length > 0 : !!email.cc) && (
                <div>
                  <span className="text-cloistr-text-muted">Cc:</span>{' '}
                  <span className="font-medium break-all">
                    {Array.isArray(email.cc) ? email.cc.join(', ') : email.cc}
                  </span>
                </div>
              )}
              {email.read_at && (
                <div>
                  <span className="text-cloistr-text-muted">Read:</span>{' '}
                  <span className="font-medium">
                    {new Date(email.read_at).toLocaleString()}
                  </span>
                </div>
              )}
            </div>

            {/* Badges */}
            <div className="mt-3 flex items-center gap-2 flex-wrap">
              {email.is_encrypted && (
                <span
                  className={`inline-flex items-center px-2.5 py-1 rounded-full text-xs ${
                    decryptedBody
                      ? 'bg-cloistr-success/10 text-cloistr-success'
                      : needsDecryption
                      ? 'bg-cloistr-warning/10 text-cloistr-warning'
                      : 'bg-cloistr-success/10 text-cloistr-success'
                  }`}
                >
                  {decryptedBody ? 'Decrypted' : needsDecryption ? 'Encrypted (tap to decrypt)' : 'Encrypted'}
                </span>
              )}
              {email.nostr_verified && (
                <span className="inline-flex items-center px-2.5 py-1 rounded-full text-xs bg-cloistr-info/10 text-cloistr-info">
                  Verified sender
                </span>
              )}
              {email.direction !== 'sent' && <SenderCheckBadge senderCheck={email.sender_check} address={email.from} />}
            </div>

            {/* Sender pubkey */}
            {email.sender_pubkey && (
              <div className="mt-2 text-xs text-cloistr-text-muted">
                Sender pubkey: {truncatePubkey(email.sender_pubkey)}
              </div>
            )}

            {/* Labels */}
            <div className="mt-3 flex items-center gap-2 flex-wrap">
              {userLabels.map(label => (
                <span key={label} className="inline-flex items-center gap-1 px-2 py-0.5 text-xs bg-cloistr-primary/10 text-cloistr-primary rounded">
                  {label}
                  <button
                    onClick={() => removeLabelMutation.mutate(label)}
                    aria-label={`Remove label ${label}`}
                    className="min-h-[44px] min-w-[44px] -my-3 -mr-2 flex items-center justify-center hover:text-cloistr-error leading-none"
                  >
                    ✕
                  </button>
                </span>
              ))}
              <button
                onClick={() => setShowLabelInput(true)}
                className="min-h-[44px] px-2 -mx-2 text-xs text-cloistr-primary hover:text-cloistr-primary-hover"
              >
                + Add label
              </button>
            </div>

            {/* Label input */}
            {showLabelInput && (
              <form onSubmit={handleAddLabel} className="mt-2 flex gap-2">
                <input
                  type="text"
                  value={labelInput}
                  onChange={e => setLabelInput(e.target.value)}
                  placeholder="Label name"
                  className="flex-1 px-2 py-1 text-sm border border-cloistr-border rounded focus:ring-2 focus:ring-cloistr-primary focus:border-cloistr-primary"
                  autoFocus
                />
                <button
                  type="submit"
                  disabled={addLabelMutation.isPending}
                  className="min-h-[44px] px-3 py-1 text-sm bg-cloistr-primary text-white rounded hover:bg-cloistr-primary-hover transition"
                >
                  Add
                </button>
                <button
                  type="button"
                  onClick={() => setShowLabelInput(false)}
                  className="min-h-[44px] px-3 py-1 text-sm text-cloistr-text-muted hover:text-cloistr-text"
                >
                  Cancel
                </button>
              </form>
            )}
          </div>

          <DeliveryStatus of={email.not_delivered} />

          {/* Decryption prompt */}
          {needsDecryption && (
            <div className="mb-4 p-4 bg-cloistr-warning/5 border border-cloistr-warning/20 rounded-lg">
              <h3 className="font-medium text-cloistr-warning mb-2">This message is encrypted</h3>
              <p className="text-sm text-cloistr-warning mb-3">
                Only you and the other people in it can read it. Your signer opens it on this device.
              </p>
              {decryptError && (
                <div className="mb-3 p-3 bg-cloistr-error/10 border border-cloistr-error/30 text-cloistr-error rounded text-sm">
                  {decryptError}
                </div>
              )}
              {hasExtension || hasNip44 ? (
                <button
                  onClick={handleDecrypt}
                  disabled={!canDecrypt || isDecrypting}
                  className="min-h-[44px] px-4 py-2 bg-cloistr-primary text-white rounded-lg hover:bg-cloistr-primary-hover disabled:opacity-50 disabled:cursor-not-allowed transition text-sm"
                >
                  {isDecrypting ? 'Decrypting…' : !hasNip44 ? 'Your signer cannot decrypt' : 'Decrypt Message'}
                </button>
              ) : (
                <p className="text-sm text-cloistr-text-muted italic">
                  Connecting your signer to decrypt…
                </p>
              )}
            </div>
          )}

          {/* Email body */}
          <div className="mb-6">
            {displayBody ? (
              <div className="prose max-w-none whitespace-pre-wrap font-mono text-sm bg-cloistr-bg-elevated p-4 rounded-lg overflow-x-auto">
                {displayBody}
              </div>
            ) : needsDecryption ? (
              <div className="text-cloistr-text-muted italic p-4 bg-cloistr-bg-elevated rounded-lg text-sm">
                [Encrypted content — tap decrypt to view]
              </div>
            ) : (
              <div className="text-cloistr-text-muted italic p-4 bg-cloistr-bg-elevated rounded-lg text-sm">
                [No message body]
              </div>
            )}
          </div>

          {/* HTML body */}
          {email.html_body && !email.is_encrypted && (
            <details
              className="mb-6"
              open={showHtml}
              onToggle={(e) => setShowHtml((e.currentTarget as HTMLDetailsElement).open)}
            >
              <summary className="cursor-pointer text-sm text-cloistr-primary hover:text-cloistr-primary-hover min-h-[44px] flex items-center">
                {showHtml ? 'Hide HTML version' : 'View HTML version'}
              </summary>
              {showHtml && (
                <iframe
                  className="mt-2 w-full border rounded-lg"
                  style={{ minHeight: '300px', height: 'auto' }}
                  srcDoc={email.html_body}
                  sandbox=""
                  title="HTML email body"
                  onLoad={(e) => {
                    const frame = e.currentTarget
                    try {
                      const h = frame.contentDocument?.documentElement.scrollHeight
                      if (h) frame.style.height = `${h + 16}px`
                    } catch {
                      // sandbox restriction — leave default height
                    }
                  }}
                />
              )}
            </details>
          )}

          {id && email.attachments && email.attachments.length > 0 && (
            <AttachmentList emailId={id} attachments={email.attachments} signer={cmSigner} />
          )}

          {/* Action buttons */}
          <div className="flex items-center gap-2 pt-4 border-t flex-wrap">
            <button
              onClick={() => navigate(`/compose?reply=${id}`)}
              className="min-h-[44px] px-4 py-2 bg-cloistr-primary text-white rounded-lg hover:bg-cloistr-primary-hover transition text-sm"
            >
              Reply
            </button>
            <button
              onClick={() => navigate(`/compose?forward=${id}`)}
              className="min-h-[44px] px-4 py-2 text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition text-sm"
            >
              Forward
            </button>
            {email.status === 'deleted' ? (
              <>
                <button
                  onClick={() => restoreMutation.mutate()}
                  disabled={restoreMutation.isPending}
                  className="min-h-[44px] px-4 py-2 text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover disabled:opacity-50 transition text-sm"
                >
                  {restoreMutation.isPending ? 'Restoring…' : 'Restore'}
                </button>
                <button
                  onClick={() => setConfirmForever(true)}
                  disabled={deleteForeverMutation.isPending}
                  className="min-h-[44px] px-4 py-2 text-cloistr-error border border-cloistr-error/30 rounded-lg hover:bg-cloistr-error/5 disabled:opacity-50 transition text-sm"
                >
                  {deleteForeverMutation.isPending ? 'Deleting…' : 'Delete forever'}
                </button>
              </>
            ) : (
              <>
                <button
                  onClick={() => archiveMutation.mutate()}
                  disabled={archiveMutation.isPending}
                  className="min-h-[44px] px-4 py-2 text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover disabled:opacity-50 transition text-sm"
                >
                  {archiveMutation.isPending ? 'Archiving…' : 'Archive'}
                </button>
                <button
                  onClick={handleDelete}
                  disabled={deleteMutation.isPending}
                  className="min-h-[44px] px-4 py-2 text-cloistr-error border border-cloistr-error/30 rounded-lg hover:bg-cloistr-error/5 disabled:opacity-50 transition text-sm"
                >
                  {deleteMutation.isPending ? 'Deleting…' : 'Delete'}
                </button>
              </>
            )}
          </div>
        </div>
      </div>

      {(deleteMutation.isError || restoreMutation.isError) && (
        <div role="alert" className="mt-4 p-3 bg-cloistr-error/10 border border-cloistr-error/40 text-cloistr-error rounded-lg text-sm">
          Could not {restoreMutation.isError ? 'restore' : 'delete'} the message. Please try again.
        </div>
      )}

      {showUndo && (
        <UndoToast
          message="Moved to Trash"
          onUndo={() => restoreMutation.mutate()}
          onDismiss={() => {
            setShowUndo(false)
            navigate('/inbox')
          }}
        />
      )}

      <ConfirmDialog
        open={confirmForever}
        title="Delete forever"
        message="This message will be permanently deleted. This cannot be undone."
        confirmLabel="Delete forever"
        confirming={deleteForeverMutation.isPending}
        error={failureText(deleteForeverMutation.error)}
        onConfirm={() => deleteForeverMutation.mutate()}
        onCancel={() => {
          setConfirmForever(false)
          deleteForeverMutation.reset()
        }}
      />
    </div>
  )
}
