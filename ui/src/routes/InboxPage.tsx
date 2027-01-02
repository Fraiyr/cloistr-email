import { useState, useCallback, useEffect } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { Link, useSearchParams } from 'react-router-dom'
import { listDate } from '../lib/list-date'
import { emailAPI, threadAPI, type Email, type EmailListResponse, type ThreadListResponse, type ThreadMessage, type ThreadSummary } from '../lib/api'
import { parseSearchQuery, hasOperators } from '../lib/search-operators'
import { loadFilterRules, applyFilterRules } from '../lib/filters'
import OldEncryptNotice from '../components/OldEncryptNotice'
import ServerModeGoneNotice from '../components/ServerModeGoneNotice'
import { ENCRYPTED_SUBJECT_PLACEHOLDER, cachedProtectedSubject } from '../lib/protected-headers'
import { openMessage } from '../lib/open-message'
import { clientModeSigner } from '../lib/client-signer'
import { useNostrAuth } from '@cloistr/auth'
import UndoToast from '../components/UndoToast'
import UndeliveredNotice from '../components/UndeliveredNotice'
import ConfirmDialog from '../components/ConfirmDialog'
import { deleteForever, failureText } from '../lib/trash'
import { signedInAccount } from '../lib/page-account'

type Folder = 'inbox' | 'sent' | 'drafts' | 'trash' | 'archive' | 'starred'

const STAR_LABEL = '\\Starred'

export default function InboxPage() {
  const [searchParams, setSearchParams] = useSearchParams()
  const queryClient = useQueryClient()

  const folder = (searchParams.get('folder') as Folder) || 'inbox'
  const page = parseInt(searchParams.get('page') || '1', 10)
  const search = searchParams.get('search') || ''
  const labelFilter = searchParams.get('label') || ''

  const [searchInput, setSearchInput] = useState(search)
  const [showTips, setShowTips] = useState(false)
  // Multi-select state
  const [selected, setSelected] = useState<Set<string>>(new Set())
  const [showBulkBar, setShowBulkBar] = useState(false)
  // Trash (R6)
  const [undoIds, setUndoIds] = useState<string[] | null>(null)
  const [confirmForeverId, setConfirmForeverId] = useState<string | null>(null)
  const [confirmEmptyTrash, setConfirmEmptyTrash] = useState(false)
  const [confirmDraftId, setConfirmDraftId] = useState<string | null>(null)

  // Build API params from folder + search operators
  const buildParams = useCallback(() => {
    const base: Record<string, unknown> = { page, limit: 25 }

    if (folder === 'inbox') {
      base.folder = 'INBOX'
    } else if (folder === 'sent') {
      base.direction = 'sent'
    } else if (folder === 'drafts') {
      base.direction = 'draft'
    } else if (folder === 'trash') {
      base.status = 'deleted'
    } else if (folder === 'archive') {
      base.folder = 'archive'
    } else if (folder === 'starred') {
      base.starred = true
    }

    if (labelFilter) {
      // label filter via the search text — backend supports label param
      base.label = labelFilter
    }

    if (search) {
      if (hasOperators(search)) {
        const parsed = parseSearchQuery(search)
        Object.assign(base, parsed.params)
      } else {
        base.search = search
      }
    }

    return base as Parameters<typeof emailAPI.list>[0]
  }, [folder, page, search, labelFilter])

  const params = buildParams()

  // The Inbox groups into conversations (R24); every other tab lists
  // individual messages as before. Only the folder decides this — group=thread
  // is a backend-level query param, not a client-side transform (design:
  // "Rejected" > "Compute threads in the browser").
  const isThreadMode = folder === 'inbox'

  const { data: response, isLoading, error } = useQuery({
    queryKey: ['emails', folder, page, search, labelFilter],
    // Inbox and every other folder return different response shapes
    // (ThreadListResponse vs EmailListResponse); the union is resolved below
    // via the isThreadMode casts on rawEmails/threads.
    queryFn: () =>
      (isThreadMode ? threadAPI.list(params) : emailAPI.list(params)) as unknown as Promise<{
        data: EmailListResponse | ThreadListResponse
      }>,
  })

  const rawEmails = (!isThreadMode && (response?.data as { emails?: Email[] } | undefined)?.emails) || []
  const emails = applyFilterRules(rawEmails, loadFilterRules())
  const rawThreads: ThreadSummary[] = (isThreadMode && (response?.data as { threads?: ThreadSummary[] } | undefined)?.threads) || []
  // A rule that marks a conversation's newest message read shows the row read.
  const threads = applyFilterRules(rawThreads, loadFilterRules()).map((t, i) =>
    t.read_at && !rawThreads[i].read_at ? { ...t, unread_count: 0 } : t,
  )
  const total = response?.data?.total || 0

  // Client-encrypted messages show a placeholder subject; the real one is inside
  // the ciphertext. Decrypting it is a browser-extension call per message, so
  // it runs only when asked, and results are kept for this tab only.
  const { signer: sessionSigner } = useNostrAuth()
  const cmSigner = clientModeSigner(sessionSigner)
  const [, setSubjectsVersion] = useState(0)
  const [decryptingSubjects, setDecryptingSubjects] = useState(false)
  const hiddenSubjects = (isThreadMode ? threads : emails).filter(
    (e: { id: string; is_encrypted: boolean; subject: string }) =>
      e.is_encrypted && e.subject === ENCRYPTED_SUBJECT_PLACEHOLDER && cachedProtectedSubject(e.id) === undefined,
  )
  const showSubjects = async () => {
    setDecryptingSubjects(true)
    try {
      for (const e of hiddenSubjects) {
        try {
          if (!cmSigner) break
          await openMessage((await emailAPI.peek(e.id)).data, cmSigner)
        } catch {
          // Not decryptable by this key; keep the placeholder.
        }
      }
    } finally {
      setDecryptingSubjects(false)
      setSubjectsVersion((v) => v + 1)
    }
  }
  const totalPages = Math.ceil(total / 25)

  // Mutations
  // `ids` is captured explicitly from `selected` at the moment handleBulk
  // runs, rather than read from the `selected` state inside onSuccess — the
  // latter clears `selected` itself, so a closure over state could race it.
  const isDraft = (id: string) => emails.find((e: Email) => e.id === id)?.folder?.toLowerCase() === 'drafts'
  const [confirmBulkDrafts, setConfirmBulkDrafts] = useState(false)
  // Said once per account: deleted mail used to be hidden, not removed.
  const noticeKey = `email_trash_notice@${signedInAccount() ?? ''}`
  const [trashNotice, setTrashNotice] = useState(() => localStorage.getItem(noticeKey) === null)
  const clearSelection = () => {
    setSelected(new Set())
    setShowBulkBar(false)
  }
  const bulkMutation = useMutation({
    mutationFn: ({ ids, action, folderArg }: { ids: string[]; action: string; folderArg?: string }): Promise<unknown> => {
      if (!isThreadMode) return emailAPI.bulk(ids, action, folderArg)
      const act = { read: threadAPI.markRead, unread: threadAPI.markUnread, archive: threadAPI.archive }[action]
      if (!act) return Promise.reject(new Error(`no such action on conversations: ${action}`))
      return Promise.all(ids.map((id) => act(id)))
    },
    // Also after a failure: some conversations may have changed.
    onError: () => queryClient.invalidateQueries({ queryKey: ['emails'] }),
    onSuccess: (_res, variables) => {
      queryClient.invalidateQueries({ queryKey: ['emails'] })
      setSelected(new Set())
      setShowBulkBar(false)
      setConfirmBulkDrafts(false)
      // Drafts are gone for good; there is nothing to bring back.
      const back = variables.ids.filter((x) => !isDraft(x))
      if (variables.action === 'delete' && back.length > 0) setUndoIds(back)
    },
  })

  // Deleting conversations: read what they hold now, ask, then delete exactly
  // those messages. One that arrives in between is not deleted unseen. Drafts
  // stay, as on the conversation page.
  const planDelete = useMutation({
    mutationFn: (threadIds: string[]) =>
      Promise.all(
        threadIds.map(async (threadId) => ({
          threadId,
          messages: (await threadAPI.peek(threadId)).data.messages.filter((m: ThreadMessage) => m.direction !== 'draft'),
        })),
      ),
  })
  const deleteThreads = useMutation({
    mutationFn: async (plan: { threadId: string; messages: ThreadMessage[] }[]) => {
      const going = plan.map((p) => ({ threadId: p.threadId, ids: p.messages.map((m) => m.id) })).filter((p) => p.ids.length > 0)
      const results = await Promise.allSettled(going.map((p) => threadAPI.delete(p.threadId, p.ids)))
      return {
        gone: going.flatMap((p, i) => (results[i].status === 'fulfilled' ? p.ids : [])),
        failed: results.some((r) => r.status === 'rejected'),
      }
    },
    onSuccess: ({ gone }) => {
      queryClient.invalidateQueries({ queryKey: ['emails'] })
      planDelete.reset()
      clearSelection()
      if (gone.length > 0) setUndoIds(gone)
    },
  })
  // Never act on rows that are no longer shown, however the list changed: a tab,
  // a page, the search and its X, a label, or the browser's Back.
  const { reset: forgetPlan } = planDelete
  useEffect(() => {
    clearSelection()
    setConfirmBulkDrafts(false)
    forgetPlan()
  }, [folder, page, search, labelFilter, forgetPlan])
  const planned = planDelete.data?.flatMap((p) => p.messages) ?? []
  const plannedPeople = [...new Map(planned.map((m) => [m.from.toLowerCase(), m.from])).values()]

  // Trash (R6): restore, delete forever, empty Trash, hard-delete a draft.
  const restoreMutation = useMutation({
    mutationFn: (id: string) => emailAPI.restore(id),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['emails'] }),
  })

  const undoMutation = useMutation({
    mutationFn: (ids: string[]) => Promise.all(ids.map((id) => emailAPI.restore(id))),
    onSettled: () => {
      queryClient.invalidateQueries({ queryKey: ['emails'] })
      setUndoIds(null)
      setSelected(new Set())
      setShowBulkBar(false)
    },
  })

  const deleteForeverMutation = useMutation({
    mutationFn: (id: string) => deleteForever(id, cmSigner),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['emails'] })
      setConfirmForeverId(null)
    },
  })

  const emptyTrashMutation = useMutation({
    mutationFn: () => deleteForever(null, cmSigner),
    onSuccess: () => setConfirmEmptyTrash(false),
    // Also after a failure: part of it may be gone.
    onSettled: () => queryClient.invalidateQueries({ queryKey: ['emails'] }),
  })

  const deleteDraftMutation = useMutation({
    mutationFn: (id: string) => emailAPI.deleteDraft(id),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['emails'] })
      setConfirmDraftId(null)
    },
  })

  const starMutation = useMutation({
    mutationFn: ({ id, starred }: { id: string; starred: boolean }) =>
      emailAPI.star(id, starred),
    onMutate: ({ id, starred }) => {
      // Optimistic update. Star is only shown on the flat (non-thread) list,
      // so the cached response here is always the plain Email list shape.
      queryClient.setQueryData(
        ['emails', folder, page, search, labelFilter],
        (old: { data: { emails: Email[] } } | undefined) => {
          if (!old) return old
          return {
            ...old,
            data: {
              ...old.data,
              emails: old.data.emails.map((e: Email) =>
                e.id === id ? { ...e, is_starred: starred } : e
              ),
            },
          }
        }
      )
    },
    onSettled: () => {
      queryClient.invalidateQueries({ queryKey: ['emails'] })
    },
  })

  // id is a message id in flat mode, a thread_id in thread mode (the row's
  // dot "marks the whole conversation" — design: "UI").
  const markReadMutation = useMutation({
    mutationFn: ({ id, read, thread }: { id: string; read: boolean; thread?: boolean }) =>
      thread
        ? read ? threadAPI.markRead(id) : threadAPI.markUnread(id)
        : read ? emailAPI.markRead(id) : emailAPI.markUnread(id),
    onSettled: () => {
      queryClient.invalidateQueries({ queryKey: ['emails'] })
    },
  })

  const handleSearch = (e: React.FormEvent) => {
    e.preventDefault()
    setSearchParams({ folder, search: searchInput, page: '1' })
  }

  const setFolder = (newFolder: Folder) => {
    setSearchParams({ folder: newFolder, page: '1' })
  }

  const setPage = (newPage: number) => {
    setSearchParams({ folder, page: newPage.toString(), search })
  }

  const toggleSelect = (id: string) => {
    setSelected((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      setShowBulkBar(next.size > 0)
      return next
    })
  }

  const rowIds = isThreadMode ? threads.map((t) => t.thread_id) : emails.map((e: Email) => e.id)
  const toggleSelectAll = () => {
    if (selected.size === rowIds.length) {
      clearSelection()
    } else {
      setSelected(new Set(rowIds))
      setShowBulkBar(true)
    }
  }

  const handleBulk = (action: string, folderArg?: string) => {
    bulkMutation.mutate({ ids: Array.from(selected), action, folderArg })
  }

  return (
    <div className="flex flex-col h-full min-h-0">
      {/* Page header */}
      <div className="flex justify-between items-center px-4 pt-4 pb-2 gap-2 flex-wrap">
        <h1 className="text-xl font-bold capitalize">{folder === 'starred' ? 'Starred' : folder}</h1>
        <div className="flex items-center gap-2">
          {folder === 'trash' && emails.length > 0 && (
            <button
              onClick={() => setConfirmEmptyTrash(true)}
              className="min-h-[44px] px-4 py-2 text-sm text-cloistr-error border border-cloistr-error/30 rounded-lg hover:bg-cloistr-error/5 transition"
            >
              Empty Trash
            </button>
          )}
          <Link
            to="/compose"
            className="min-h-[44px] min-w-[44px] flex items-center px-4 py-2 bg-cloistr-primary text-white rounded-lg hover:bg-cloistr-primary-hover transition text-sm font-medium"
          >
            Compose
          </Link>
        </div>
      </div>

      <UndeliveredNotice />
      <div className="mx-4 mb-2 space-y-2 empty:hidden"><OldEncryptNotice /><ServerModeGoneNotice /></div>

      {folder === 'trash' && trashNotice && emails.length > 0 && (
        <div className="mx-4 mb-2 p-3 flex items-center gap-3 bg-cloistr-bg-elevated border border-cloistr-border rounded-lg text-sm">
          <p className="flex-1">Messages you deleted earlier were kept. Empty Trash removes them for good.</p>
          <button
            type="button"
            onClick={() => {
              localStorage.setItem(noticeKey, '1')
              setTrashNotice(false)
            }}
            className="min-h-[44px] px-3 border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition"
          >
            Got it
          </button>
        </div>
      )}

      {/* Folder tabs: all six fit a phone; they scroll only below that */}
      <div className="overflow-x-auto border-b">
        <div className="flex gap-0 min-w-max w-full">
          {(['inbox', 'sent', 'drafts', 'starred', 'archive', 'trash'] as Folder[]).map((f) => (
            <button
              key={f}
              onClick={() => setFolder(f)}
              aria-current={folder === f ? 'page' : undefined}
              className={`min-h-[44px] min-w-[44px] flex-1 sm:flex-none px-1.5 sm:px-4 py-2 capitalize text-sm transition whitespace-nowrap ${
                folder === f
                  ? 'border-b-2 border-cloistr-primary text-cloistr-primary font-medium'
                  : 'text-cloistr-text-muted hover:text-cloistr-text hover:bg-cloistr-bg-hover'
              }`}
            >
              {f}
            </button>
          ))}
        </div>
      </div>

      {/* Search bar */}
      <form onSubmit={handleSearch} className="px-4 py-2">
        <div className="flex gap-2">
          <input
            type="text"
            aria-label="Search mail"
            value={searchInput}
            onChange={(e) => setSearchInput(e.target.value)}
            placeholder="Search mail"
            className="flex-1 min-w-0 px-3 py-2 border border-cloistr-border rounded-lg focus:ring-2 focus:ring-cloistr-primary focus:border-cloistr-primary text-sm"
          />
          <button
            type="submit"
            className="min-h-[44px] min-w-[44px] px-3 py-2 bg-cloistr-bg-elevated text-cloistr-text rounded-lg hover:bg-cloistr-bg-hover transition text-sm"
          >
            Search
          </button>
          {search && (
            <button
              type="button"
              className="min-h-[44px] min-w-[44px] px-3 py-2 text-cloistr-text-muted hover:text-cloistr-text text-sm"
              onClick={() => {
                setSearchInput('')
                setSearchParams({ folder, page: '1' })
              }}
            >
              ✕
            </button>
          )}
          <button
            type="button"
            onClick={() => setShowTips((v) => !v)}
            aria-expanded={showTips}
            aria-label="Search tips"
            title="Search tips"
            className="min-h-[44px] min-w-[44px] text-cloistr-text-muted hover:text-cloistr-text text-sm"
          >
            ?
          </button>
        </div>
        {showTips && (
          <p className="mt-1 text-xs text-cloistr-text-muted">
            You can narrow a search with from:alice, to:bob, subject:hello, has:attachment, is:unread, is:starred,
            after:2026-01-31 or before:2026-12-31.
          </p>
        )}
      </form>

      {/* Bulk action bar */}
      {showBulkBar && (
        <div className="px-4 py-2 bg-cloistr-bg-elevated border-b flex items-center gap-2 flex-wrap">
          <span className="text-sm text-cloistr-text-muted mr-1">{selected.size} selected</span>
          <button
            onClick={() => handleBulk('read')}
            disabled={bulkMutation.isPending}
            className="min-h-[44px] px-3 py-1 text-sm border border-cloistr-border rounded hover:bg-cloistr-bg-hover transition"
          >
            Mark read
          </button>
          <button
            onClick={() => handleBulk('unread')}
            disabled={bulkMutation.isPending}
            className="min-h-[44px] px-3 py-1 text-sm border border-cloistr-border rounded hover:bg-cloistr-bg-hover transition"
          >
            Mark unread
          </button>
          {folder === 'trash' ? (
            <button
              onClick={() => undoMutation.mutate(Array.from(selected))}
              disabled={undoMutation.isPending}
              className="min-h-[44px] px-3 py-1 text-sm border border-cloistr-border rounded hover:bg-cloistr-bg-hover transition"
            >
              Restore
            </button>
          ) : (
            <>
          <button
            onClick={() => handleBulk('archive')}
            disabled={bulkMutation.isPending}
            className="min-h-[44px] px-3 py-1 text-sm border border-cloistr-border rounded hover:bg-cloistr-bg-hover transition"
          >
            Archive
          </button>
          {!isThreadMode && (
          <button
            onClick={() => handleBulk('star')}
            disabled={bulkMutation.isPending}
            className="min-h-[44px] px-3 py-1 text-sm border border-cloistr-border rounded hover:bg-cloistr-bg-hover transition"
          >
            Star
          </button>
          )}
          <button
            onClick={() => {
              if (isThreadMode) planDelete.mutate(Array.from(selected))
              else if (Array.from(selected).some(isDraft)) setConfirmBulkDrafts(true)
              else handleBulk('delete')
            }}
            disabled={bulkMutation.isPending || planDelete.isPending}
            className="min-h-[44px] px-3 py-1 text-sm text-cloistr-error border border-cloistr-error/30 rounded hover:bg-cloistr-error/5 transition"
          >
            Delete
          </button>
            </>
          )}
          <button
            onClick={clearSelection}
            className="min-h-[44px] ml-auto px-3 py-1 text-sm text-cloistr-text-muted hover:text-cloistr-text"
          >
            Cancel
          </button>
        </div>
      )}

      {/* Loading state */}
      {isLoading && (
        <div className="flex-1 overflow-y-auto">
          {[1, 2, 3, 4, 5].map((i) => (
            <div key={i} className="px-4 py-3 border-b animate-pulse">
              <div className="h-4 bg-cloistr-bg-hover rounded w-1/3 mb-2"></div>
              <div className="h-3 bg-cloistr-bg-hover rounded w-1/4"></div>
            </div>
          ))}
        </div>
      )}

      {hiddenSubjects.length > 0 && cmSigner && (
        <div className="mx-4 my-2 flex items-center justify-between gap-2 text-sm text-cloistr-text-muted">
          <span>{hiddenSubjects.length} encrypted subject{hiddenSubjects.length === 1 ? '' : 's'} hidden</span>
          <button
            onClick={showSubjects}
            disabled={decryptingSubjects}
            className="min-h-[44px] px-3 py-1 rounded border border-cloistr-border hover:bg-cloistr-bg-hover disabled:opacity-50"
          >
            {decryptingSubjects ? 'Decrypting…' : 'Show subjects'}
          </button>
        </div>
      )}

      {/* Error state */}
      {error && (
        <div className="mx-4 my-2 bg-cloistr-error/10 border border-cloistr-error/40 text-cloistr-error rounded-lg p-4 text-sm">
          Error loading emails. Please try again.
        </div>
      )}

      {/* Empty state */}
      {!isLoading && !error && (isThreadMode ? threads : emails).length === 0 && (
        <div className="flex-1 flex flex-col items-center justify-center text-cloistr-text-muted py-12">
          <div className="text-5xl mb-4">📭</div>
          <p className="text-base">
            {search ? 'No emails match your search' : `No emails in ${folder}`}
          </p>
        </div>
      )}

      {/* Conversation list (Inbox only — R24) */}
      {!isLoading && isThreadMode && threads.length > 0 && (
        <div className="flex-1 overflow-y-auto">
          <div className="flex items-center gap-2 px-4 py-2 border-b bg-cloistr-bg-elevated text-xs text-cloistr-text-muted">
            <label className="w-11 h-11 -ml-2 -my-2 flex items-center justify-center cursor-pointer">
              <input
                type="checkbox"
                checked={selected.size === threads.length}
                onChange={toggleSelectAll}
                aria-label="Select all"
                className="w-4 h-4 accent-cloistr-primary"
              />
            </label>
            <span>{total} conversation{total !== 1 ? 's' : ''}</span>
          </div>
          {threads.map((t: ThreadSummary) => {
            const isUnread = t.unread_count > 0
            const isSelected = selected.has(t.thread_id)
            return (
              <div
                key={t.thread_id}
                className={`flex items-center gap-2 px-4 py-3 border-b transition select-none ${isUnread ? 'bg-cloistr-info/5' : ''} ${isSelected ? 'bg-cloistr-primary/10' : 'hover:bg-cloistr-bg-hover'}`}
              >
                <button
                  onClick={() => toggleSelect(t.thread_id)}
                  aria-label={isSelected ? 'Deselect' : 'Select'}
                  className="flex-shrink-0 w-11 h-11 flex items-center justify-center -ml-2 -my-1"
                >
                  <input
                    type="checkbox"
                    checked={isSelected}
                    readOnly
                    tabIndex={-1}
                    aria-hidden="true"
                    className="w-4 h-4 accent-cloistr-primary pointer-events-none"
                  />
                </button>
                <Link
                  to={`/conversations/${encodeURIComponent(t.thread_id)}`}
                  className="flex-1 min-w-0 min-h-[44px] flex flex-col justify-center gap-0.5"
                >
                  <div className="flex items-center gap-2 justify-between">
                    <span className={`truncate text-sm ${isUnread ? 'font-semibold' : 'font-medium'} text-cloistr-text`}>
                      {t.participants.length > 1 ? t.participants.join(', ') : t.from}
                    </span>
                    <span className="flex-shrink-0 text-xs text-cloistr-text-muted ml-2">
                      {listDate(t.created_at)}
                    </span>
                  </div>
                  <div className="flex items-center gap-1.5 min-w-0">
                    <span className={`truncate text-sm ${isUnread ? 'font-medium' : ''} text-cloistr-text`}>
                      {cachedProtectedSubject(t.id) ?? (t.subject || '(No subject)')}
                    </span>
                    {t.message_count > 1 && (
                      <span
                        className="flex-shrink-0 text-xs px-1.5 py-0 rounded-full bg-cloistr-bg-hover text-cloistr-text-muted"
                        aria-label={`${t.message_count} messages`}
                      >
                        {t.message_count}
                      </span>
                    )}
                    {t.is_encrypted && (
                      <span className="flex-shrink-0 text-xs text-cloistr-success" title="Encrypted">🔒</span>
                    )}
                    {t.nostr_verified && (
                      <span className="flex-shrink-0 text-xs text-cloistr-info" title="Verified sender">✓</span>
                    )}
                    {t.has_attachments && (
                      <span className="flex-shrink-0 text-xs text-cloistr-text-muted" title="Has attachments">📎</span>
                    )}
                    {t.labels?.includes(STAR_LABEL) && (
                      <span className="flex-shrink-0 text-xs text-yellow-400" title="Starred">★</span>
                    )}
                  </div>
                  {t.labels && t.labels.some((l) => l !== STAR_LABEL) && (
                    <div className="flex gap-1 flex-wrap mt-0.5">
                      {t.labels.filter((l) => l !== STAR_LABEL).map((label) => (
                        <span key={label} className="px-1.5 py-0 text-xs bg-cloistr-primary/10 text-cloistr-primary rounded">
                          {label}
                        </span>
                      ))}
                    </div>
                  )}
                </Link>
                <div className="flex-shrink-0 flex items-center gap-1">
                  <button
                    onClick={(e) => {
                      e.stopPropagation()
                      markReadMutation.mutate({ id: t.thread_id, read: isUnread, thread: true })
                    }}
                    aria-label={isUnread ? 'Mark read' : 'Mark unread'}
                    title={isUnread ? 'Mark read' : 'Mark unread'}
                    className="min-w-[44px] min-h-[44px] flex items-center justify-center text-cloistr-text-muted hover:text-cloistr-text"
                  >
                    {isUnread ? (
                      <span className="w-2 h-2 rounded-full bg-cloistr-primary inline-block"></span>
                    ) : (
                      <span className="text-xs leading-none">●</span>
                    )}
                  </button>
                </div>
              </div>
            )
          })}
        </div>
      )}

      {/* Email list */}
      {!isLoading && !isThreadMode && emails.length > 0 && (
        <div className="flex-1 overflow-y-auto">
          {/* Select-all row */}
          <div className="flex items-center gap-2 px-4 py-2 border-b bg-cloistr-bg-elevated text-xs text-cloistr-text-muted">
            <label className="w-11 h-11 -ml-2 -my-2 flex items-center justify-center cursor-pointer">
              <input
                type="checkbox"
                checked={selected.size === emails.length && emails.length > 0}
                onChange={toggleSelectAll}
                aria-label="Select all"
                className="w-4 h-4 accent-cloistr-primary"
              />
            </label>
            <span>{total} email{total !== 1 ? 's' : ''}</span>
          </div>

          {emails.map((email: Email) => {
            const isUnread = !email.read_at
            const isSelected = selected.has(email.id)
            const isStarred = email.is_starred ||
              (email.labels || []).includes(STAR_LABEL)

            return (
              <div
                key={email.id}
                className={`flex items-center gap-2 px-4 py-3 border-b transition cursor-pointer select-none
                  ${isUnread ? 'bg-cloistr-info/5' : ''}
                  ${isSelected ? 'bg-cloistr-primary/10' : 'hover:bg-cloistr-bg-hover'}`}
              >
                {/* Checkbox — 44px touch target */}
                <button
                  onClick={() => toggleSelect(email.id)}
                  aria-label={isSelected ? 'Deselect' : 'Select'}
                  className="flex-shrink-0 w-11 h-11 flex items-center justify-center -ml-2 -my-1"
                >
                  <input
                    type="checkbox"
                    checked={isSelected}
                    readOnly
                    tabIndex={-1}
                    aria-hidden="true"
                    className="w-4 h-4 accent-cloistr-primary pointer-events-none"
                  />
                </button>

                {/* Star button — 44px touch target */}
                {folder !== 'trash' && (
                <button
                  onClick={(e) => {
                    e.stopPropagation()
                    starMutation.mutate({ id: email.id, starred: !isStarred })
                  }}
                  aria-label={isStarred ? 'Unstar' : 'Star'}
                  className="flex-shrink-0 w-11 h-11 flex items-center justify-center -my-1 text-lg leading-none"
                >
                  <span className={isStarred ? 'text-yellow-400' : 'text-cloistr-text-muted opacity-30'}>
                    ★
                  </span>
                </button>
                )}

                {/* Clickable email row */}
                <Link
                  to={folder === 'drafts' ? `/compose?draft=${email.id}` : `/emails/${email.id}`}
                  className="flex-1 min-w-0 min-h-[44px] flex flex-col justify-center gap-0.5"
                >
                  <div className="flex items-center gap-2 justify-between">
                    <span className={`truncate text-sm ${isUnread ? 'font-semibold' : 'font-medium'} text-cloistr-text`}>
                      {folder === 'sent' ? `To: ${email.to}` : email.from}
                    </span>
                    <span className="flex-shrink-0 text-xs text-cloistr-text-muted ml-2">
                      {listDate(email.created_at)}
                    </span>
                  </div>
                  <div className="flex items-center gap-1.5 min-w-0">
                    <span className={`truncate text-sm ${isUnread ? 'font-medium' : ''} text-cloistr-text`}>
                      {cachedProtectedSubject(email.id) ?? (email.subject || '(No subject)')}
                    </span>
                    {email.is_encrypted && (
                      <span className="flex-shrink-0 text-xs text-cloistr-success" title="Encrypted">🔒</span>
                    )}
                    {email.nostr_verified && (
                      <span className="flex-shrink-0 text-xs text-cloistr-info" title="Verified sender">✓</span>
                    )}
                    {email.has_attachments && (
                      <span className="flex-shrink-0 text-xs text-cloistr-text-muted" title="Has attachments">📎</span>
                    )}
                  </div>
                  {/* Labels */}
                  {email.labels && email.labels.filter(l => l !== STAR_LABEL).length > 0 && (
                    <div className="flex gap-1 flex-wrap mt-0.5">
                      {email.labels.filter(l => l !== STAR_LABEL).map(label => (
                        <span
                          key={label}
                          className="px-1.5 py-0 text-xs bg-cloistr-primary/10 text-cloistr-primary rounded"
                        >
                          {label}
                        </span>
                      ))}
                    </div>
                  )}
                </Link>

                {/* Quick actions: mark read/unread (desktop hover + always visible) */}
                <div className="flex-shrink-0 flex items-center gap-1">
                  {folder === 'trash' ? (
                    <>
                      <button
                        onClick={(e) => {
                          e.stopPropagation()
                          restoreMutation.mutate(email.id)
                        }}
                        disabled={restoreMutation.isPending}
                        aria-label="Restore"
                        title="Restore"
                        className="min-w-[44px] min-h-[44px] px-2 flex items-center justify-center text-sm text-cloistr-text-muted hover:text-cloistr-text disabled:opacity-50"
                      >
                        Restore
                      </button>
                      {/* On a phone it would leave no room for the sender; it is on the message page. */}
                      <button
                        onClick={(e) => {
                          e.stopPropagation()
                          setConfirmForeverId(email.id)
                        }}
                        aria-label="Delete forever"
                        title="Delete forever"
                        className="min-w-[44px] min-h-[44px] px-2 hidden sm:flex items-center justify-center text-sm text-cloistr-error hover:text-cloistr-error"
                      >
                        Delete forever
                      </button>
                    </>
                  ) : folder === 'drafts' ? (
                    <button
                      onClick={(e) => {
                        e.stopPropagation()
                        setConfirmDraftId(email.id)
                      }}
                      aria-label="Delete draft"
                      title="Delete draft"
                      className="min-w-[44px] min-h-[44px] px-2 flex items-center justify-center text-sm text-cloistr-error hover:text-cloistr-error"
                    >
                      Delete
                    </button>
                  ) : (
                    <button
                      onClick={(e) => {
                        e.stopPropagation()
                        markReadMutation.mutate({ id: email.id, read: !email.read_at })
                      }}
                      aria-label={email.read_at ? 'Mark unread' : 'Mark read'}
                      title={email.read_at ? 'Mark unread' : 'Mark read'}
                      className="min-w-[44px] min-h-[44px] flex items-center justify-center text-cloistr-text-muted hover:text-cloistr-text"
                    >
                      {email.read_at ? (
                        <span className="text-xs leading-none">●</span>
                      ) : (
                        <span className="w-2 h-2 rounded-full bg-cloistr-primary inline-block"></span>
                      )}
                    </button>
                  )}
                </div>
              </div>
            )
          })}
        </div>
      )}

      {/* Pagination */}
      {totalPages > 1 && (
        <div className="px-4 py-3 border-t flex justify-center items-center gap-2 flex-shrink-0">
          <button
            onClick={() => setPage(page - 1)}
            disabled={page === 1}
            className="min-h-[44px] px-4 py-2 rounded border border-cloistr-border hover:bg-cloistr-bg-hover disabled:opacity-50 disabled:cursor-not-allowed text-sm"
          >
            Previous
          </button>
          <span className="text-sm text-cloistr-text-muted">
            Page {page} of {totalPages}
          </span>
          <button
            onClick={() => setPage(page + 1)}
            disabled={page === totalPages}
            className="min-h-[44px] px-4 py-2 rounded border border-cloistr-border hover:bg-cloistr-bg-hover disabled:opacity-50 disabled:cursor-not-allowed text-sm"
          >
            Next
          </button>
        </div>
      )}

      {(bulkMutation.isError || restoreMutation.isError || undoMutation.isError || planDelete.isError || deleteThreads.isError || deleteThreads.data?.failed) && (
        <div role="alert" className="m-4 p-3 bg-cloistr-error/10 border border-cloistr-error/40 text-cloistr-error rounded-lg text-sm">
          That did not work for every message. Please try again.
        </div>
      )}

      {undoIds && (
        <UndoToast
          message="Moved to Trash"
          onUndo={() => undoMutation.mutate(undoIds)}
          onDismiss={() => setUndoIds(null)}
        />
      )}

      <ConfirmDialog
        open={confirmForeverId !== null}
        title="Delete forever"
        message="This message will be permanently deleted. This cannot be undone."
        confirmLabel="Delete forever"
        confirming={deleteForeverMutation.isPending}
        error={failureText(deleteForeverMutation.error)}
        onConfirm={() => confirmForeverId && deleteForeverMutation.mutate(confirmForeverId)}
        onCancel={() => {
          setConfirmForeverId(null)
          deleteForeverMutation.reset()
        }}
      />

      <ConfirmDialog
        open={confirmEmptyTrash}
        title="Empty Trash"
        message="Every message in Trash will be permanently deleted. This cannot be undone."
        confirmLabel="Empty Trash"
        confirming={emptyTrashMutation.isPending}
        error={failureText(emptyTrashMutation.error)}
        onConfirm={() => emptyTrashMutation.mutate()}
        onCancel={() => {
          setConfirmEmptyTrash(false)
          emptyTrashMutation.reset()
        }}
      />

      <ConfirmDialog
        open={planDelete.isSuccess}
        title="Move to Trash"
        message={`${planDelete.data?.length === 1 ? '1 conversation' : `${planDelete.data?.length} conversations`} with ${planned.length === 1 ? '1 message' : `${planned.length} messages`} from ${plannedPeople.length === 1 ? '1 person' : `${plannedPeople.length} people`} (${plannedPeople.slice(0, 3).join(', ')}${plannedPeople.length > 3 ? ', …' : ''}).`}
        confirmLabel="Move to Trash"
        confirming={deleteThreads.isPending}
        onConfirm={() => planDelete.data && deleteThreads.mutate(planDelete.data)}
        onCancel={() => planDelete.reset()}
      />

      <ConfirmDialog
        open={confirmBulkDrafts}
        title="Delete drafts"
        message="Drafts do not go to Trash: they are deleted for good. This cannot be undone."
        confirmLabel="Delete"
        confirming={bulkMutation.isPending}
        error={failureText(bulkMutation.error)}
        onConfirm={() => handleBulk('delete')}
        onCancel={() => {
          setConfirmBulkDrafts(false)
          bulkMutation.reset()
        }}
      />

      <ConfirmDialog
        open={confirmDraftId !== null}
        title="Delete draft"
        message="This draft will be permanently deleted. This cannot be undone."
        confirmLabel="Delete"
        confirming={deleteDraftMutation.isPending}
        error={failureText(deleteDraftMutation.error)}
        onConfirm={() => confirmDraftId && deleteDraftMutation.mutate(confirmDraftId)}
        onCancel={() => {
          setConfirmDraftId(null)
          deleteDraftMutation.reset()
        }}
      />
    </div>
  )
}
