import { isAxiosError } from 'axios'
import { useState, useEffect, useRef } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery } from '@tanstack/react-query'
import axios from 'axios'
import { SignerRecovery } from '@cloistr/ui/components'
import { emailAPI, keyAPI, encryptionAPI, type SendEmailRequest, type Email, type AttachmentRequest } from '../lib/api'
import {
  type EncryptionMode,
} from '../lib/nostr'
import {
  quoteBody,
  forwardBlock,
  replySubject,
  forwardSubject,
  buildClientModeSend,
  buildReferencesChain,
  messageText,
  normalizeMessageId,
  replyRecipients,
  resolveClientRecipients,
  RecipientKeyError,
  isEncryptionRefusal,
} from '../lib/email-compose'
import { clientModeSigner } from '../lib/client-signer'
import { fetchAttachment, openedMessage, openMessage } from '../lib/open-message'
import { useNostrAuth } from '@cloistr/auth'
import { cachedProtectedSubject } from '../lib/protected-headers'
import { composeDraftKey, saveDraft, loadDraft, clearDraft, draftsOwner, hasDraftContent } from '../lib/draft-autosave'
import ConfirmDialog from '../components/ConfirmDialog'
import { failureText } from '../lib/trash'
import { onLeaveAccount, signedInAccount } from '../lib/page-account'
import { readSignature } from '../lib/account-prefs'
import { contentDigest, sendOnce } from '../lib/send-once'
import { reportUnsent, type Unsent } from '../lib/unsent'
import NoAddressNotice from '../components/NoAddressNotice'
import { buildServerDraft, openServerDraft, SERVER_DRAFT_DELAY_MS } from '../lib/server-draft'

/**
 * The compose mode a stored preference stands for. The backend stores the
 * client-side mode as 'e2e'; 'client' is accepted too.
 */
function preferredComposeMode(pref: string | undefined): EncryptionMode {
  if (pref === 'e2e' || pref === 'client') return 'client'
  if (pref === 'server') return 'server'
  return 'none'
}

// Max per-file size to accept (20 MiB). Hard limit from Blossom backend.
const MAX_ATTACHMENT_BYTES = 20 * 1024 * 1024

/** Read a File as standard base64 string. Resolves with the encoded data. */
function fileToBase64(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => {
      const result = reader.result as string
      // result is a data URL: "data:<type>;base64,<b64>"
      const b64 = result.split(',')[1] ?? ''
      resolve(b64)
    }
    reader.onerror = () => reject(new Error('Failed to read file'))
    reader.readAsDataURL(file)
  })
}

export default function ComposePage() {
  const [searchParams] = useSearchParams()
  const replyId = searchParams.get('reply')
  const replyAll = searchParams.get('all') === '1'
  const forwardId = searchParams.get('forward')
  // A server draft being resumed (Drafts folder links here).
  const draftParam = searchParams.get('draft')
  const originalId = replyId || forwardId

  const [to, setTo] = useState('')
  const [cc, setCc] = useState('')
  const [subject, setSubject] = useState('')
  const [body, setBody] = useState('')
  const [encryptionMode, setEncryptionMode] = useState<EncryptionMode>('none')
  const [showCc, setShowCc] = useState(false)
  const [recipientPubkey, setRecipientPubkey] = useState<string | null>(null)
  const [isDiscovering, setIsDiscovering] = useState(false)
  const [discoveryError, setDiscoveryError] = useState<string | null>(null)
  const [attachments, setAttachments] = useState<AttachmentRequest[]>([])
  const [attachmentError, setAttachmentError] = useState<string | null>(null)
  // Track whether the form has been pre-populated from the original email.
  const [prefilled, setPrefilled] = useState(false)

  const fileInputRef = useRef<HTMLInputElement>(null)

  // Draft autosave state
  const draftKey = composeDraftKey({ replyId: replyId && replyAll ? `${replyId}-all` : replyId, forwardId })
  // savedAt timestamp of the restored draft; null means no restoration happened.
  const [draftRestoredAt, setDraftRestoredAt] = useState<number | null>(null)
  // True once the initial draft-restore check has completed.
  const hasInitializedDraft = useRef(false)
  // Server draft: its id once created (or the one being resumed), and whether
  // the resumed draft has loaded (no saving over it before then).
  const serverDraftId = useRef<string | null>(draftParam)
  const serverDraftReady = useRef(!draftParam)
  const [serverDraftStatus, setServerDraftStatus] = useState<'saving' | 'saved' | 'error' | 'unsealed' | null>(null)
  // Whether the encryption mode is settled: taken from the user's preference,
  // a restored or resumed draft, or an explicit choice. Nothing is saved to
  // the server before then, so text typed while the page still sits on its
  // 'none' default never reaches the server as plaintext.
  const [modeSettled, setModeSettled] = useState(false)
  // True while the server's copy of this draft is plaintext. Switching to an
  // encrypted mode then overwrites it immediately rather than after the
  // typing delay.
  const serverCopyPlain = useRef(false)

  const navigate = useNavigate()

  // Check available encryption modes
  // Client mode runs on the session's signer (Cloistr signer or extension).
  const { signer: sessionSigner } = useNostrAuth()
  const cmSigner = clientModeSigner(sessionSigner)
  const hasNip44 = cmSigner !== null

  // Load the original email when replying or forwarding
  const { data: originalResponse } = useQuery({
    queryKey: ['email', originalId],
    queryFn: () => (originalId ? emailAPI.get(originalId) : Promise.reject('No ID')),
    enabled: !!originalId,
  })

  const originalEmail = originalResponse?.data as Email | undefined

  // A reply to, or forward of, an encrypted message starts encrypted whatever
  // the user's default, because it carries the decrypted subject and may quote
  // the decrypted text. Sending it without encryption is an explicit choice
  // made after a warning (plainConfirmed), never a default or a fallback.
  // A server draft that was saved sealed counts the same way: it may be a
  // reply to encrypted mail, and the draft does not record what it answers.
  const [draftSealed, setDraftSealed] = useState(false)
  const originalEncrypted =
    draftSealed ||
    (!!originalEmail &&
      (originalEmail.is_encrypted ||
        !!originalEmail.requires_client_decryption ||
        cachedProtectedSubject(originalEmail.id) !== undefined))
  // Until the original has loaded (or if it failed to), it may be encrypted:
  // treat it so, for the Send check and the server save.
  const originalPending = !!originalId && !originalEmail
  const treatEncrypted = originalEncrypted || originalPending
  // Server-side mode encrypts the body only; its subject travels readable, so
  // it needs the same confirm as no encryption.
  const subjectReadable = encryptionMode === 'none' || encryptionMode === 'server'
  const [plainConfirmed, setPlainConfirmed] = useState(false)
  const plainNeedsConfirm = treatEncrypted && subjectReadable && !plainConfirmed
  // A forward is sent only once it holds the original. An encrypted original is
  // decrypted here first; without that the message would go out as a header
  // block with nothing under it.
  const [forwardFilled, setForwardFilled] = useState(false)
  const [openError, setOpenError] = useState(false)
  const [openAttempt, setOpenAttempt] = useState(0)
  const [carryingFiles, setCarryingFiles] = useState(false)
  const [filesLeftOut, setFilesLeftOut] = useState<string[]>([])
  const forwardPending = !!forwardId && !forwardFilled
  // A confirm covers one mode choice: any change of mode asks again.
  useEffect(() => setPlainConfirmed(false), [encryptionMode])

  // The user's preferred encryption mode. Until it loads (or if it fails to)
  // the mode is not settled and nothing is saved to the server.
  const { data: capResponse } = useQuery({
    queryKey: ['encryption-capabilities'],
    queryFn: () => encryptionAPI.getCapabilities(),
  })
  useEffect(() => {
    if (!capResponse || modeSettled || draftParam) return
    setEncryptionMode(preferredComposeMode(capResponse.data?.preferred_mode))
    setModeSettled(true)
  }, [capResponse]) // eslint-disable-line react-hooks/exhaustive-deps

  // An explicit choice in the mode picker settles the mode.
  const chooseMode = (mode: EncryptionMode) => {
    setEncryptionMode(mode)
    setModeSettled(true)
  }

  // A draft the server holds in readable form is not also kept here: only its
  // id is, and it is read from the server again.
  const [savedDraftId, setSavedDraftId] = useState(() => {
    if (draftParam) return null
    const local = loadDraft(draftKey)
    return local?.serverId && !hasDraftContent(local) ? local.serverId : null
  })
  const resumeId = draftParam ?? savedDraftId
  // The page is locked until the draft is in it: text typed before would be
  // overwritten when it arrives.
  const [resuming, setResuming] = useState(resumeId !== null)
  const [resumeFailed, setResumeFailed] = useState(false)
  const [resumeAttempt, setResumeAttempt] = useState(0)
  const startNew = () => {
    clearDraft(draftKey)
    setSavedDraftId(null)
    serverDraftId.current = null
    serverDraftReady.current = true
    setPrefilled(false)
    setForwardFilled(false)
    setResuming(false)
    setResumeFailed(false)
  }

  // Resume a server draft: it takes the place of the local autosave.
  useEffect(() => {
    if (!resumeId) return
    let cancelled = false
    setResuming(true)
    setResumeFailed(false)
    emailAPI
      .get(resumeId)
      .then((res) => (res.data ? openServerDraft(res.data as Email, cmSigner) : null))
      .then((fields) => {
        if (cancelled) return
        // Sent or deleted elsewhere: start as if there had been none.
        if (!fields) return draftParam ? setResumeFailed(true) : startNew()
        setTo(fields.to)
        setCc(fields.cc)
        setShowCc(fields.cc !== '')
        setSubject(fields.subject)
        setBody(fields.body)
        setEncryptionMode(fields.encryptionMode)
        setDraftSealed(fields.encryptionMode !== 'none')
        setModeSettled(true)
        serverCopyPlain.current = fields.encryptionMode === 'none'
        setPrefilled(true)
        serverDraftReady.current = true
        setResuming(false)
      })
      .catch((err) => {
        if (cancelled) return
        const gone = isAxiosError(err) && (err.response?.status === 404 || err.response?.status === 410)
        if (gone && !draftParam) startNew()
        else setResumeFailed(true)
      })
    return () => {
      cancelled = true
    }
  }, [resumeId, resumeAttempt]) // eslint-disable-line react-hooks/exhaustive-deps

  // On mount: attempt to restore a previously saved draft.
  useEffect(() => {
    if (draftParam) {
      hasInitializedDraft.current = true
      return
    }
    if (savedDraftId) {
      serverDraftId.current = savedDraftId
      serverDraftReady.current = false
      setPrefilled(true)
      setForwardFilled(true)
      hasInitializedDraft.current = true
      return
    }
    const draft = loadDraft(draftKey)
    if (draft?.serverId) serverDraftId.current = draft.serverId
    if (draft && hasDraftContent(draft)) {
      setTo(draft.to)
      setCc(draft.cc)
      setSubject(draft.subject)
      setBody(draft.body)
      setEncryptionMode(draft.encryptionMode)
      setModeSettled(true)
      setShowCc(draft.showCc)
      setPrefilled(true)
      setForwardFilled(true)
      setDraftRestoredAt(draft.savedAt)
    }
    hasInitializedDraft.current = true
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  // Pre-populate the form once the original email arrives
  useEffect(() => {
    if (!originalEmail || prefilled) return
    setPrefilled(true)
    if (originalEncrypted) {
      setEncryptionMode('client')
      setModeSettled(true)
    }

    const signature = readSignature()
    const sigBlock = signature ? `\n\n-- \n${signature}` : ''

    if (replyId) {
      const people = replyRecipients(originalEmail, replyAll)
      setTo(people.to)
      setCc(people.cc.join(', '))
      setShowCc(people.cc.length > 0)
      setSubject(replySubject(cachedProtectedSubject(originalEmail.id) ?? originalEmail.subject))
      const date = new Date(originalEmail.created_at).toLocaleString()
      // Encrypted text is quoted only if the user has opened it.
      const text = messageText(originalEmail) || openedMessage(originalEmail.id)?.body
      setBody(sigBlock + (text ? quoteBody(originalEmail.from, date, text) : ''))
    }
  }, [originalEmail, replyId, forwardId, prefilled])

  // Fill in a forward: decrypt the original if needed, then its text and files.
  const signerReady = cmSigner !== null
  useEffect(() => {
    if (!forwardId || !originalEmail || forwardFilled) return
    let cancelled = false
    setOpenError(false)
    const fill = async () => {
      let subject = originalEmail.subject
      let text = messageText(originalEmail)
      await null // so a run that is cancelled at once adds nothing
      if (originalEmail.requires_client_decryption) {
        if (!cmSigner) throw new Error('no signer')
        const opened = await openMessage(originalEmail, cmSigner)
        subject = opened.subject ?? subject
        text = opened.body
      }
      if (cancelled) return
      const signature = readSignature()
      const date = new Date(originalEmail.created_at).toLocaleString()
      setSubject(forwardSubject(subject))
      // Keep anything typed while the original was being opened.
      setBody((typed) => typed + (signature ? `\n\n-- \n${signature}` : '') + forwardBlock(originalEmail.from, date, subject, text))
      setForwardFilled(true)

      const files = originalEmail.attachments ?? []
      if (files.length === 0) return
      setCarryingFiles(true)
      const results = await Promise.allSettled(
        files.map((f) => (f.missing ? Promise.reject(new Error('missing')) : fetchAttachment(originalEmail.id, f, cmSigner))),
      )
      // Not guarded by `cancelled`: filling in the text re-runs this effect.
      setAttachments((have) => [...have, ...results.flatMap((r) => (r.status === 'fulfilled' ? [r.value] : []))])
      setFilesLeftOut(files.filter((_, i) => results[i].status === 'rejected').map((f) => f.filename))
      setCarryingFiles(false)
    }
    fill().catch(() => {
      if (!cancelled) setOpenError(true)
    })
    return () => {
      cancelled = true
    }
  }, [originalEmail, forwardId, forwardFilled, signerReady, openAttempt]) // eslint-disable-line react-hooks/exhaustive-deps

  // A restored forward has its text, but files are never kept in a draft.
  useEffect(() => {
    if (forwardId && draftRestoredAt && originalEmail?.attachments) {
      setFilesLeftOut(originalEmail.attachments.map((f) => f.filename))
    }
  }, [forwardId, draftRestoredAt, originalEmail])

  // On a fresh compose (no reply/forward), prepend the signature once
  useEffect(() => {
    if (originalId) return
    const signature = readSignature()
    if (signature && !prefilled) {
      setPrefilled(true)
      setBody(`\n\n-- \n${signature}`)
    }
  }, [originalId, prefilled])

  // Somebody else signed in: save now, or the last words typed would be lost.
  // The text the server holds in readable form, to see whether it is current.
  const onServer = useRef<string | null>(null)
  const written = JSON.stringify([to, cc, subject, body, encryptionMode])
  // What the server has, sealed or not.
  const savedText = useRef<string | null>(null)
  const writtenNow = useRef(written)
  writtenNow.current = written
  const saveNow = useRef((_signedOut?: boolean) => {})
  saveNow.current = (signedOut = false) => {
    const draft = { to, cc, subject, body, encryptionMode, showCc, savedAt: Date.now(), serverId: serverDraftId.current ?? undefined }
    if (hasInitializedDraft.current && !forwardPending && hasDraftContent(draft) && onServer.current !== written) {
      saveDraft(draftKey, draft, { sensitive: signedOut || treatEncrypted || encryptionMode !== 'none' })
    }
  }
  useEffect(() => {
    const off = onLeaveAccount(() => saveNow.current())
    return () => {
      off()
      // Signed out from another app: the page is taken away with the message on
      // it. Keep that in this tab only; a sign-out leaves nothing on disk. (A
      // sign-out here has given up the drafts already, so nothing is saved.)
      if (!signedInAccount()) saveNow.current(true)
    }
  }, [])

  const unsent = useRef<() => Unsent>(() => 'none')
  unsent.current = () => {
    const signature = (readSignature()).trim()
    const text = body.trim()
    if (attachments.length > 0) return savedText.current === written ? 'saved-without-files' : 'unsaved'
    if (!to.trim() && !cc.trim() && !subject.trim() && (text === '' || text === `-- \n${signature}`)) return 'none'
    return savedText.current === written ? 'saved' : 'unsaved'
  }
  useEffect(() => reportUnsent(() => unsent.current()), [])

  // Debounced autosave
  useEffect(() => {
    if (!hasInitializedDraft.current || forwardPending) return

    const timer = setTimeout(() => saveNow.current(), 1500)

    return () => clearTimeout(timer)
  }, [to, cc, subject, body, encryptionMode, showCc, draftKey, treatEncrypted, forwardPending])

  // Debounced server save: the first save creates the draft, later saves
  // update it. An encrypted draft is sealed to the sender first; with no
  // signer able to do that it stays local only. When the server's copy is
  // plaintext and the mode has just become encrypted, the save runs at once,
  // and if the draft cannot be sealed the plaintext copy is blanked instead.
  useEffect(() => {
    if (!hasInitializedDraft.current || !serverDraftReady.current || !modeSettled || forwardPending) return
    // Never store a plaintext copy of a reply to encrypted mail before the
    // user has confirmed sending it without encryption.
    if (plainNeedsConfirm) return
    const replacingPlain = encryptionMode !== 'none' && serverCopyPlain.current && serverDraftId.current !== null
    if (!replacingPlain && !hasDraftContent({ to, cc, subject, body, encryptionMode, showCc, savedAt: 0 })) return

    const timer = setTimeout(async () => {
      const owner = draftsOwner()
      const slow = setTimeout(() => setServerDraftStatus('saving'), 1000)
      try {
        let req = await buildServerDraft({ to, cc, subject, body, encryptionMode }, cmSigner)
        const blanked = !req && replacingPlain
        if (blanked) {
          req = { to: to.trim(), subject: '', body: '', encryption_mode: 'none' }
        }
        if (!req) return
        if (serverDraftId.current) {
          await emailAPI.updateDraft(serverDraftId.current, req)
        } else {
          const res = await emailAPI.createDraft(req)
          serverDraftId.current = res.data.id
        }
        serverCopyPlain.current = req.encryption_mode === 'none' && (req.body !== '' || req.subject !== '')
        if (blanked) {
          // The server holds nothing of the message now; this page does.
          savedText.current = null
          onServer.current = null
          setServerDraftStatus('unsealed')
          return
        }
        setServerDraftStatus('saved')
        savedText.current = written
        // Unless something was typed meanwhile, the readable copy here has done
        // its work. Leave only the id, to reopen the draft after a reload.
        if (encryptionMode === 'none' && writtenNow.current === written && draftsOwner() === owner) {
          onServer.current = written
          clearDraft(draftKey)
          if (!draftParam) {
            const id = serverDraftId.current ?? undefined
            saveDraft(draftKey, { to: '', cc: '', subject: '', body: '', encryptionMode, showCc: false, savedAt: Date.now(), serverId: id })
          }
        }
      } catch {
        setServerDraftStatus('error')
      } finally {
        clearTimeout(slow)
      }
    }, replacingPlain ? 0 : SERVER_DRAFT_DELAY_MS)

    return () => clearTimeout(timer)
  }, [to, cc, subject, body, encryptionMode, modeSettled, forwardPending]) // eslint-disable-line react-hooks/exhaustive-deps

  // Discover recipient's pubkey when email changes
  useEffect(() => {
    const discoverKey = async () => {
      if (!to || !to.includes('@')) {
        setRecipientPubkey(null)
        setDiscoveryError(null)
        return
      }

      setIsDiscovering(true)
      setDiscoveryError(null)

      try {
        const response = await keyAPI.discover(to)
        if (response.data.found && response.data.pubkey) {
          setRecipientPubkey(response.data.pubkey)
        } else {
          setRecipientPubkey(null)
          if (encryptionMode !== 'none') {
            setDiscoveryError('Recipient has no known Nostr identity for encryption')
          }
        }
      } catch {
        setRecipientPubkey(null)
        if (encryptionMode !== 'none') {
          setDiscoveryError('Could not discover recipient key')
        }
      } finally {
        setIsDiscovering(false)
      }
    }

    const debounce = setTimeout(discoverKey, 500)
    return () => clearTimeout(debounce)
  }, [to, encryptionMode])

  // File picker handler
  const handleFilePick = async (e: React.ChangeEvent<HTMLInputElement>) => {
    setAttachmentError(null)
    const files = Array.from(e.target.files || [])
    if (!files.length) return

    const toAdd: AttachmentRequest[] = []
    for (const file of files) {
      if (file.size > MAX_ATTACHMENT_BYTES) {
        setAttachmentError(`${file.name} is too large (max 20 MiB per file)`)
        continue
      }
      try {
        const b64 = await fileToBase64(file)
        toAdd.push({ filename: file.name, content_type: file.type || undefined, data_base64: b64 })
      } catch {
        setAttachmentError(`Failed to read ${file.name}`)
      }
    }
    setAttachments(prev => [...prev, ...toAdd])
    // Reset the file input so the same file can be added again if needed
    if (fileInputRef.current) fileInputRef.current.value = ''
  }

  const removeAttachment = (index: number) => {
    setAttachments(prev => prev.filter((_, i) => i !== index))
  }

  // Send email mutation
  const sendMutation = useMutation({
    // withoutEncryption: the user chose "Send without encryption" after an
    // encrypted send was refused. Never set automatically.
    mutationFn: async (opts?: { withoutEncryption?: boolean }) => {
      const mode: EncryptionMode = opts?.withoutEncryption ? 'none' : encryptionMode
      const files = attachments.map((f) => [f.filename, f.data_base64.length])
      const content = await contentDigest([to, cc, subject, body, mode, files])
      // Each saved draft is a message of its own.
      return sendOnce(draftParam ? `${draftKey}:${draftParam}` : draftKey, content, () => buildSend(mode))
    },
    onSuccess: (result) => {
      clearDraft(draftKey)
      // The draft is now a sent message; hard-delete the server draft copy
      // (DELETE /email/drafts/{id}) rather than moving it to Trash.
      if (serverDraftId.current) {
        emailAPI.deleteDraft(serverDraftId.current).catch(() => {})
        serverDraftId.current = null
      }
      const missed = (result.recipient_results ?? []).filter((r) => !r.success)
      // Not a failed send: whoever got it, or may have, must not get it twice.
      const filesNotKept = result.files_not_kept ?? 0
      const copyMissing = result.sent_copy_missing ?? false
      navigate('/inbox', missed.length > 0 || filesNotKept > 0 || copyMissing
        ? { state: { undelivered: missed.map((r) => ({ email: r.email, why: r.error, unknown: r.unknown, waiting: r.waiting })), filesNotKept, copyMissing } }
        : undefined)
    },
  })
  // The button says "Sending..." at once; a slow send says that it is alive.
  const [sendIsSlow, setSendIsSlow] = useState(false)
  useEffect(() => {
    setSendIsSlow(false)
    if (!sendMutation.isPending) return
    const timer = setTimeout(() => setSendIsSlow(true), 5000)
    return () => clearTimeout(timer)
  }, [sendMutation.isPending])

  const buildSend = async (mode: EncryptionMode): Promise<SendEmailRequest> => {
    let sendRequest: SendEmailRequest = {
      to: [to],
      subject,
      body,
      encryption_mode: mode,
      ...(replyId && originalEmail?.message_id
        ? {
            in_reply_to: normalizeMessageId(originalEmail.message_id),
            references: buildReferencesChain(originalEmail.references, originalEmail.message_id),
          }
        : {}),
      ...(attachments.length > 0 ? { attachments } : {}),
    }

    if (cc) {
      sendRequest.cc = cc
        .split(',')
        .map((e) => e.trim())
        .filter(Boolean)
    }

    if (mode === 'client') {
      if (!recipientPubkey) {
        throw new Error('Cannot encrypt: recipient public key not found')
      }
      if (!cmSigner) {
        throw new Error('Cannot encrypt: your signer cannot encrypt messages')
      }

      // Everyone gets the same message, so it is encrypted for To AND every
      // CC; anyone without a key stops the send by name.
      const recipients = await resolveClientRecipients(
        [to, ...(sendRequest.cc ?? [])],
        { [to.trim()]: recipientPubkey },
        async (email) => {
          const res = await keyAPI.discover(email)
          return res.data.found && res.data.pubkey ? res.data.pubkey : null
        },
      )
      sendRequest = {
        ...sendRequest,
        ...(await buildClientModeSend({ subject, body, attachments }, recipients, cmSigner)),
      }
    } else if (mode === 'server' && recipientPubkey) {
      sendRequest.recipient_pubkeys = { [to]: recipientPubkey }
    }

    return sendRequest
  }

  const handleSend = async () => {
    if (plainNeedsConfirm || forwardPending || carryingFiles) return
    if (!to || !subject || !body) {
      alert('Please fill in all required fields')
      return
    }

    if (encryptionMode !== 'none' && !recipientPubkey) {
      alert('Cannot encrypt: recipient has no known Nostr identity')
      return
    }

    // mutate, not mutateAsync: a failed send is shown from the mutation's
    // error state, and an awaited rejection here went unhandled.
    sendMutation.mutate()
  }

  // Discard: hard-deletes the server draft and the local autosave, then
  // leaves compose. Only shown when resuming an existing server draft
  // (?draft=<id>) — a fresh, never-saved compose has nothing to discard.
  const [confirmDiscard, setConfirmDiscard] = useState(false)
  const discardMutation = useMutation({
    mutationFn: () => (draftParam ? emailAPI.deleteDraft(draftParam) : Promise.reject('No draft id')),
    onSuccess: () => {
      clearDraft(draftKey)
      navigate('/inbox')
    },
  })

  const canEncrypt = recipientPubkey !== null

  // An encrypted send that was refused for an encryption reason can go out as
  // ordinary email, but only when the user says so.
  const refusedForEncryption = sendMutation.isError && isEncryptionRefusal(sendMutation.error)
  const sendWithoutEncryption = () => {
    setEncryptionMode('none')
    // For a reply to encrypted mail, stop at the warning instead of sending.
    // A confirm given for a readable subject in server mode does not cover
    // sending the whole message in clear.
    if (treatEncrypted && (encryptionMode !== 'none' || !plainConfirmed)) {
      setModeSettled(true)
      sendMutation.reset()
      return
    }
    sendMutation.mutate({ withoutEncryption: true })
  }

  return (
    <div className="flex flex-col min-h-0 overflow-y-auto p-4 md:p-6">
      <h1 className="text-2xl md:text-3xl font-bold mb-4">
        {replyId ? 'Reply' : forwardId ? 'Forward' : 'Compose Email'}
      </h1>

      {serverDraftStatus && (
        <p className="text-xs text-muted-foreground" role="status">
          {serverDraftStatus === 'saving' ? 'Saving…' : serverDraftStatus === 'saved' ? 'Draft saved' : serverDraftStatus === 'unsealed' ? 'Not saved in Drafts: your signer cannot encrypt it. It is only on this page.' : 'Draft could not be saved to the server; it is kept in this browser'}
        </p>
      )}
      <NoAddressNotice />
      {resumeFailed && (
        <div role="alert" className="mb-4 flex flex-wrap items-center gap-3 px-4 py-3 bg-cloistr-error/10 border border-cloistr-error/40 text-cloistr-error rounded-lg text-sm">
          <span className="flex-1">Your saved draft could not be opened. It is still in Drafts.</span>
          <button
            type="button"
            onClick={() => setResumeAttempt((n) => n + 1)}
            className="min-h-[44px] px-4 border border-cloistr-error/40 rounded-lg hover:bg-cloistr-error/5 transition"
          >
            Try again
          </button>
          {!draftParam && (
            <button
              type="button"
              onClick={startNew}
              className="min-h-[44px] px-4 border border-cloistr-error/40 rounded-lg hover:bg-cloistr-error/5 transition"
            >
              Start a new message
            </button>
          )}
        </div>
      )}
      {resuming && !resumeFailed && (
        <p role="status" className="mb-2 text-sm text-cloistr-text-muted">Opening your draft…</p>
      )}
      {/* Draft restored banner */}
      {draftRestoredAt !== null && (
        <div className="mb-4 flex items-center justify-between gap-3 px-4 py-3 bg-amber-50 border border-amber-300 rounded-lg text-amber-800 dark:bg-amber-900/20 dark:border-amber-700 dark:text-amber-300">
          <span className="text-sm font-medium">
            Draft restored from{' '}
            {new Date(draftRestoredAt).toLocaleString(undefined, {
              month: 'short',
              day: 'numeric',
              hour: '2-digit',
              minute: '2-digit',
            })}
          </span>
          <button
            type="button"
            aria-label="Dismiss draft restored notice"
            onClick={() => setDraftRestoredAt(null)}
            className="min-h-[44px] min-w-[44px] flex items-center justify-center text-amber-700 hover:text-amber-900 dark:text-amber-400 dark:hover:text-amber-200 text-lg leading-none"
          >
            &times;
          </button>
        </div>
      )}

      <fieldset disabled={resuming} className="border-0 min-w-0 m-0 bg-cloistr-bg rounded-lg shadow p-4 md:p-6 max-w-3xl w-full">
        {/* To Field */}
        <div className="mb-4">
          <div className="flex items-center justify-between mb-1">
            <label className="block text-sm font-medium text-cloistr-text">To</label>
            {!showCc && (
              <button
                type="button"
                onClick={() => setShowCc(true)}
                className="text-sm text-cloistr-primary hover:text-cloistr-primary-hover min-h-[44px] flex items-center"
              >
                Add CC
              </button>
            )}
          </div>
          <input
            type="email"
            value={to}
            onChange={(e) => setTo(e.target.value)}
            placeholder="recipient@example.com"
            className="w-full px-3 py-2 border border-cloistr-border rounded-lg focus:ring-2 focus:ring-cloistr-primary focus:border-cloistr-primary"
          />
          {to && (
            <div className="mt-1 text-sm">
              {isDiscovering && (
                <span className="text-cloistr-text-muted">Discovering recipient identity...</span>
              )}
              {!isDiscovering && recipientPubkey && (
                <span className="text-cloistr-success">
                  Nostr identity found - encryption available
                </span>
              )}
              {!isDiscovering && !recipientPubkey && to.includes('@') && (
                <span className="text-cloistr-text-muted">
                  No Nostr identity found - encryption unavailable
                </span>
              )}
              {discoveryError && (
                <span className="text-cloistr-warning">{discoveryError}</span>
              )}
            </div>
          )}
        </div>

        {/* CC Field */}
        {showCc && (
          <div className="mb-4">
            <label className="block text-sm font-medium text-cloistr-text mb-1">CC</label>
            <input
              type="text"
              value={cc}
              onChange={(e) => setCc(e.target.value)}
              placeholder="email1@example.com, email2@example.com"
              className="w-full px-3 py-2 border border-cloistr-border rounded-lg focus:ring-2 focus:ring-cloistr-primary focus:border-cloistr-primary"
            />
          </div>
        )}

        {/* Subject Field */}
        <div className="mb-4">
          <label className="block text-sm font-medium text-cloistr-text mb-1">
            Subject
          </label>
          <input
            type="text"
            value={subject}
            onChange={(e) => setSubject(e.target.value)}
            placeholder="Email subject"
            className="w-full px-3 py-2 border border-cloistr-border rounded-lg focus:ring-2 focus:ring-cloistr-primary focus:border-cloistr-primary"
          />
        </div>

        {/* Body Field */}
        <div className="mb-4">
          <label className="block text-sm font-medium text-cloistr-text mb-1">
            Message
          </label>
          {forwardPending && !openError && (
            <div role="status" className="mb-2 text-sm text-cloistr-text">Opening the original message…</div>
          )}
          {forwardPending && openError && (
            <div role="alert" className="mb-2 p-3 bg-cloistr-error/10 border border-cloistr-error/40 text-cloistr-error rounded-lg text-sm">
              This message could not be decrypted, so there is nothing to forward.
              <button
                type="button"
                onClick={() => setOpenAttempt((n) => n + 1)}
                className="ml-3 min-h-[44px] px-4 py-2 text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition"
              >
                Try again
              </button>
            </div>
          )}
          <textarea
            value={body}
            onChange={(e) => setBody(e.target.value)}
            placeholder="Write your message..."
            rows={12}
            className="w-full px-3 py-2 border border-cloistr-border rounded-lg focus:ring-2 focus:ring-cloistr-primary focus:border-cloistr-primary font-mono text-sm"
          />
        </div>

        {/* Attachments */}
        <div className="mb-4">
          {carryingFiles && (
            <div role="status" className="mb-2 text-sm text-cloistr-text">Adding the original's attachments…</div>
          )}
          {filesLeftOut.length > 0 && (
            <div className="mb-2 text-sm text-cloistr-text">
              Not included from the original: {filesLeftOut.join(', ')}
            </div>
          )}
          {/* Hidden file input */}
          <input
            ref={fileInputRef}
            type="file"
            multiple
            className="sr-only"
            aria-hidden="true"
            tabIndex={-1}
            onChange={handleFilePick}
          />

          {/* Attachment list */}
          {attachments.length > 0 && (
            <div className="mb-2 flex flex-wrap gap-2">
              {attachments.map((att, i) => (
                <div
                  key={i}
                  className="flex items-center gap-2 px-3 py-1.5 bg-cloistr-bg-elevated border border-cloistr-border rounded-lg text-sm"
                >
                  <span className="text-base leading-none">📎</span>
                  <span className="truncate max-w-[180px]">{att.filename}</span>
                  {att.content_type && (
                    <span className="text-xs text-cloistr-text-muted">{att.content_type}</span>
                  )}
                  <button
                    type="button"
                    onClick={() => removeAttachment(i)}
                    aria-label={`Remove attachment ${att.filename}`}
                    className="min-h-[44px] min-w-[44px] flex items-center justify-center text-cloistr-text-muted hover:text-cloistr-error transition"
                  >
                    ✕
                  </button>
                </div>
              ))}
            </div>
          )}

          {attachmentError && (
            <div className="mb-2 text-sm text-cloistr-error">{attachmentError}</div>
          )}

          <button
            type="button"
            onClick={() => fileInputRef.current?.click()}
            className="min-h-[44px] flex items-center gap-2 px-3 py-2 text-sm text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition"
          >
            <span className="text-base leading-none">📎</span>
            Attach files
          </button>
        </div>

        {/* Encryption Options */}
        <div className="mb-6 p-4 bg-cloistr-bg-elevated rounded-lg">
          <label className="block text-sm font-medium text-cloistr-text mb-3">
            Encryption
          </label>
          <div className="space-y-3">
            <label className="flex items-start min-h-[44px] cursor-pointer">
              <input
                type="radio"
                name="encryption"
                value="none"
                checked={encryptionMode === 'none'}
                onChange={() => chooseMode('none')}
                className="mt-1 w-4 h-4 text-cloistr-primary"
              />
              <div className="ml-3">
                <span className="font-medium">No encryption</span>
                <p className="text-sm text-cloistr-text-muted">
                  Sent as ordinary email. Mail servers on the way can read it.
                </p>
              </div>
            </label>

            <label
              className={`flex items-start min-h-[44px] ${canEncrypt ? 'cursor-pointer' : 'opacity-50 cursor-not-allowed'}`}
            >
              <input
                type="radio"
                name="encryption"
                value="server"
                checked={encryptionMode === 'server'}
                onChange={() => canEncrypt && chooseMode('server')}
                disabled={!canEncrypt}
                className="mt-1 w-4 h-4 text-cloistr-primary"
              />
              <div className="ml-3">
                <span className="font-medium">On our server, with your signer app</span>
                <p className="text-sm text-cloistr-text-muted">
                  Our server sees the text for a moment. The subject is not encrypted. For one recipient, without
                  attachments.
                  {!canEncrypt && ' The recipient needs a Nostr key.'}
                </p>
              </div>
            </label>

            <label
              className={`flex items-start min-h-[44px] ${canEncrypt && hasNip44 ? 'cursor-pointer' : 'opacity-50 cursor-not-allowed'}`}
            >
              <input
                type="radio"
                name="encryption"
                value="client"
                checked={encryptionMode === 'client'}
                onChange={() => canEncrypt && hasNip44 && chooseMode('client')}
                disabled={!canEncrypt || !hasNip44}
                className="mt-1 w-4 h-4 text-cloistr-primary"
              />
              <div className="ml-3">
                <div className="flex items-center gap-2">
                  <span className="font-medium">In your browser (recommended)</span>
                  {hasNip44 && (
                    <span className="px-2 py-0.5 bg-cloistr-success/10 text-cloistr-success text-xs rounded">
                      End-to-end
                    </span>
                  )}
                </div>
                <p className="text-sm text-cloistr-text-muted">
                  {hasNip44
                    ? 'Only you and the recipients can read it. Our server cannot.'
                    : 'Your signer cannot encrypt messages.'}
                  {hasNip44 && !canEncrypt && ' The recipient needs a Nostr key.'}
                </p>
              </div>
            </label>
          </div>
        </div>

        {encryptionMode !== 'none' && (
          <p className="mb-4 text-sm text-cloistr-text-muted">
            The way between the mail servers is encrypted if the other server supports it. Your message text is encrypted either way; the addresses and an unprotected subject are not.
          </p>
        )}

        {treatEncrypted && subjectReadable && (
          <div role="alert" className="mb-4 p-4 bg-cloistr-warning/10 border border-cloistr-warning/40 rounded-lg text-sm">
            <p className="font-medium text-cloistr-text">
              {forwardId
                ? 'You are forwarding an encrypted message.'
                : replyId
                  ? 'You are replying to an encrypted message.'
                  : 'This draft was saved encrypted.'}
            </p>
            <p className="mt-1 text-cloistr-text-muted">
              {encryptionMode === 'server'
                ? 'Encryption by the server protects the text but not the subject: the subject travels as ordinary email that mail servers on the way can read.'
                : 'Without encryption, the subject, your text and any quoted text travel as ordinary email that mail servers on the way can read.'}
              {originalPending && ' The original message has not loaded, so Mail treats it as encrypted.'}
            </p>
            {plainConfirmed ? (
              <p className="mt-2 text-cloistr-text">
                {encryptionMode === 'server' ? 'The subject will be sent readable.' : 'This message will be sent without encryption.'}
              </p>
            ) : (
              <button
                type="button"
                onClick={() => setPlainConfirmed(true)}
                className="mt-3 min-h-[44px] px-4 py-2 text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition"
              >
                {encryptionMode === 'server' ? 'Send with a readable subject anyway' : 'Send without encryption anyway'}
              </button>
            )}
          </div>
        )}

        {/* Error Display
            Two cases:
            - AxiosError: a backend/network failure (wrong path, server error, etc.)
              Show the standard error banner.
            - Anything else: came from the signer path (nip07Encrypt, or a
              client-side signing step). Show SignerRecovery so the user sees
              "you are still signed in" rather than a bare error message that
              reads like a logout. Retry re-runs the full send; Go back navigates
              to the inbox without clearing session state. */}
        {sendMutation.isPending && sendIsSlow && (
          <p role="status" className="mb-4 text-sm text-cloistr-text-muted">
            Sending… This is taking longer than usual. Please keep this page open.
          </p>
        )}
        {sendMutation.isError && (
          axios.isAxiosError(sendMutation.error) || sendMutation.error instanceof RecipientKeyError ? (
            <div className="mb-4 p-4 bg-cloistr-error/10 border border-cloistr-error/40 text-cloistr-error rounded-lg">
              {/* The server's reason (e.g. a refused end-to-end send) beats
                  axios's generic "Request failed with status code 400". */}
              {(axios.isAxiosError(sendMutation.error) &&
                (sendMutation.error.response?.data as { message?: string } | undefined)?.message) ||
                sendMutation.error.message ||
                'Error sending email'}
              {refusedForEncryption && (
                <div className="mt-3 flex items-center gap-3 flex-wrap">
                  <span className="text-cloistr-text">Nothing was sent. You can send it as ordinary, unencrypted email instead.</span>
                  <button
                    type="button"
                    onClick={sendWithoutEncryption}
                    disabled={sendMutation.isPending}
                    className="min-h-[44px] px-4 py-2 text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover disabled:opacity-50 transition"
                  >
                    Send without encryption
                  </button>
                </div>
              )}
            </div>
          ) : (
            <div className="mb-4">
              <SignerRecovery
                error={sendMutation.error}
                onRetry={() => { void sendMutation.mutateAsync() }}
                onGoBack={() => navigate(replyId || forwardId ? `/emails/${originalId}` : '/inbox')}
                retrying={sendMutation.isPending}
              />
            </div>
          )
        )}

        {/* Action Buttons */}
        <div className="flex items-center gap-3 flex-wrap">
          <button
            onClick={handleSend}
            disabled={sendMutation.isPending || !to || !subject || !body || plainNeedsConfirm || forwardPending || carryingFiles}
            className="min-h-[44px] px-6 py-2 bg-cloistr-primary text-white font-medium rounded-lg hover:bg-cloistr-primary-hover disabled:opacity-50 disabled:cursor-not-allowed transition"
          >
            {sendMutation.isPending ? 'Sending...' : 'Send'}
          </button>
          <button
            onClick={() => navigate(replyId || forwardId ? `/emails/${originalId}` : '/inbox')}
            className="min-h-[44px] px-6 py-2 text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition"
          >
            Cancel
          </button>
          {draftParam && (
            <button
              type="button"
              onClick={() => setConfirmDiscard(true)}
              disabled={discardMutation.isPending}
              className="min-h-[44px] px-6 py-2 text-cloistr-error border border-cloistr-error/30 rounded-lg hover:bg-cloistr-error/5 disabled:opacity-50 transition"
            >
              {discardMutation.isPending ? 'Discarding…' : 'Discard'}
            </button>
          )}

          {encryptionMode !== 'none' && (
            <span className="ml-auto text-sm text-cloistr-text-muted">
              {encryptionMode === 'client' ? 'Client-encrypted' : 'Server-encrypted'}
            </span>
          )}
        </div>
      </fieldset>

      <ConfirmDialog
        open={confirmDiscard}
        title="Discard draft"
        message="This draft will be deleted for good. This cannot be undone."
        confirmLabel="Discard draft"
        confirming={discardMutation.isPending}
        error={failureText(discardMutation.error)}
        onConfirm={() => discardMutation.mutate()}
        onCancel={() => {
          setConfirmDiscard(false)
          discardMutation.reset()
        }}
      />
    </div>
  )
}
