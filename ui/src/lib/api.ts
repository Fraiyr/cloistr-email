import axios, { AxiosError } from 'axios'
import type { EncryptionMode } from './nostr'
import { ACCOUNT_HEADER, AccountChangedError, accountRefused, pageAccount, tokenForRequest } from './page-account'

// Origin prefix for the API. In production this is empty (same-origin: nginx
// proxies /api → backend), so baseURL becomes /api/v1. Use ?? not || so an
// intentionally-empty value is honored (|| would fall through to localhost and,
// combined with a VITE_API_URL of "/api", produced the /api/api/... double
// prefix that 404'd every call). Dev can set VITE_API_URL=http://localhost:8080.
const API_URL = import.meta.env.VITE_API_URL ?? ''

// Create axios instance with base URL
export const api = axios.create({
  baseURL: `${API_URL}/api/v1`,
  headers: {
    'Content-Type': 'application/json',
  },
})

// V2 API for email operations (with encryption support)
export const apiV2 = axios.create({
  baseURL: `${API_URL}/api/v2`,
  headers: {
    'Content-Type': 'application/json',
  },
})

// Add token to requests if available.
//
// READS access_token, NOT session_token.
//
// BackendAuthProvider's token refresh (POST /api/v1/auth/refresh) rotates the
// session: the backend atomically deletes the old Redis session and issues a
// new token. The refresh callback in @cloistr/ui only updates `access_token`
// (and `token_expiry`) in localStorage — it has no knowledge of the email
// app's `session_token` alias.
//
// If this interceptor reads `session_token`, the first refresh invalidates the
// old token in Redis while `session_token` still holds the stale value. Every
// subsequent v2 API call sends the dead token and gets 401 "invalid session
// token", while `token-info` (which BackendAuthProvider calls with the fresh
// `access_token`) returns 200 — causing the login-inbox redirect loop and the
// "Error loading emails" error on mobile.
//
// Reading `access_token` directly means the interceptor always tracks whatever
// BackendAuthProvider has confirmed as the live session token.
//
// The stored token may belong to somebody who signed in from another tab since:
// tokenForRequest refuses then, and the header lets the server refuse too.
const addAuthToken = (config: any) => {
  const token = tokenForRequest()
  if (token) config.headers.Authorization = `Bearer ${token}`
  // Also without a token: the server then reads the sign-in cookie all Cloistr
  // apps share, which may be somebody else's.
  if (pageAccount()) config.headers[ACCOUNT_HEADER] = pageAccount()
  return config
}

let ending: Promise<boolean> = Promise.resolve(true)

/** Whether Mail's server ended the session at the last sign-out on this page. */
export const serverSessionEnded = () => ending

/**
 * Ends this session on Mail's server. Call it before the token is cleared.
 * Not through axios: its 401 handler redirects, and this must never get in the
 * way of leaving. keepalive lets it finish if the page goes away.
 */
export function endServerSession(): void {
  const token = localStorage.getItem('access_token')
  if (!token) return
  const answer = fetch(`${API_URL}/api/v1/auth/logout`, {
    method: 'POST',
    headers: { Authorization: `Bearer ${token}` },
    keepalive: true,
  }).then((r) => r.ok || r.status === 401, () => false)
  ending = Promise.race([answer, new Promise<boolean>((done) => setTimeout(() => done(false), 10_000))])
}

api.interceptors.request.use(addAuthToken)
apiV2.interceptors.request.use(addAuthToken)

// Handle auth errors
//
// SIGNER-RESILIENCE NOTE (2026-08-23):
//
// DO NOT clear localStorage here. The old code cleared all four auth keys on
// any 401, which caused two separate problems:
//
//   1. A relay hiccup could prevent useActiveKeyReScope from refreshing the
//      JWT. The next API call would then 401, and this handler would wipe the
//      session — logging the user out for a transient network blip.
//
//   2. Partial clears (the previous version) left access_token intact but
//      removed session_token, causing BackendAuthProvider to think the session
//      was valid while every API call immediately 401'd again (the redirect
//      loop the loop-breaker in App.tsx was added to catch).
//
// BackendAuthProvider.validateToken() now owns cleanup. When a 401 arrives
// here we redirect to /login without touching localStorage. On remount,
// validateToken() runs:
//   - If access_token is expired by timestamp -> clearAuth() removes it + resets state
//   - If access_token is present but backend rejects it -> clearAuth() does the same
//
// In both cases the user ends up on /login with a clean state.
// The loop-breaker in App.tsx catches any oscillation if validateToken keeps
// failing (>3 redirects in 1.5s) and clears everything as a last resort.
const handleAuthError = (error: AxiosError) => {
  if (error.response?.status === 409 && (error.response.data as { code?: string })?.code === 'ACCOUNT_CHANGED') {
    accountRefused()
    return Promise.reject(new AccountChangedError())
  }
  if (error.response?.status === 401) {
    window.location.replace('/login')
  }
  return Promise.reject(error)
}

api.interceptors.response.use((response) => response, handleAuthError)
apiV2.interceptors.response.use((response) => response, handleAuthError)

// ============================================================================
// Types
// ============================================================================

export interface Attachment {
  attachment_id: string
  filename: string
  content_type?: string
  data_base64?: string       // set when fetched individually
  ciphertext?: string        // set when client-side encrypted
  requires_client_decryption?: boolean
  missing?: boolean          // the content was never saved; only the name is known
}

/** Somebody who has not got a sent message: still tried when trying_until is set. */
export interface NotDelivered {
  email: string
  trying_until?: string
  unknown?: boolean
  error?: string
}

export interface Email {
  id: string
  message_id?: string
  in_reply_to?: string
  references?: string        // space-separated RFC 2822 References value
  from: string
  to: string | string[]
  cc?: string | string[]
  subject: string
  body?: string
  html_body?: string
  encrypted_body?: string
  is_encrypted: boolean
  encryption_mode?: EncryptionMode
  requires_client_decryption?: boolean
  sender_pubkey?: string
  sender_npub?: string
  folder: string
  labels?: string[]
  is_starred?: boolean
  has_attachments?: boolean
  attachments?: Attachment[]  // populated in detail view
  created_at: string
  read_at?: string
  // Nostr signature verification (RFC-002)
  nostr_verified?: boolean
  nostr_verified_at?: string
  direction?: 'sent' | 'received' | 'draft'
  own_addresses?: string[]   // the user's own addresses (detail view)
  not_delivered?: NotDelivered[]
  // Conversations (R24-R29)
  thread_id?: string
  sender_check?: string
  // Trash (R6). "deleted" on a message currently in Trash; deleted_at is its
  // move-to-Trash timestamp. Absent (undefined) for live mail.
  status?: string
  deleted_at?: string
}

// ============================================================================
// Conversations (threads) — R24-R29
// ============================================================================

/** One row in a `GET /email?group=thread` response: a whole conversation. */
export interface ThreadSummary {
  thread_id: string
  message_count: number
  unread_count: number
  participants: string[]
  id: string
  from: string
  to: string
  subject: string
  folder: string
  created_at: string
  read_at?: string
  is_encrypted: boolean
  sender_check?: string
  labels?: string[]
  has_attachments?: boolean
  nostr_verified?: boolean
}

export interface ThreadListResponse {
  threads: ThreadSummary[]
  total: number
  page: number
  limit: number
}

/** One message inside `GET /email/thread/{id}`. Same shape as Email, plus thread fields. */
export interface ThreadMessage {
  id: string
  from: string
  to: string[]
  cc?: string[]
  subject: string
  body?: string
  html_body?: string
  encrypted_body?: string
  is_encrypted: boolean
  encryption_mode?: string
  requires_client_decryption: boolean
  sender_pubkey?: string
  message_id?: string
  in_reply_to?: string
  references?: string
  thread_id: string
  sender_check?: string
  new_participant: boolean
  direction?: 'sent' | 'received' | 'draft'
  not_delivered?: NotDelivered[]
  folder: string
  labels?: string[]
  attachments?: Attachment[]
  nostr_verified?: boolean
  nostr_verified_at?: string
  created_at: string
  read_at?: string
}

export interface ThreadResponse {
  thread_id: string
  messages: ThreadMessage[]
  own_addresses?: string[]
}

export interface EmailListResponse {
  emails: Email[]
  total: number
  page: number
  limit: number
}

export interface AttachmentRequest {
  filename: string
  content_type?: string
  data_base64: string  // standard base64-encoded bytes
  // Client-side mode: the sender's own signed Blossom upload authorization
  // (kind 24242) for exactly these bytes, so the server can store the
  // attachment without signing for the user.
  upload_auth?: SignedNostrEvent
}

export interface SignedNostrEvent {
  id: string
  pubkey: string
  created_at: number
  kind: number
  tags: string[][]
  content: string
  sig: string
}

export interface SendEmailRequest {
  /** The same for every attempt at one message: the server sends it once. */
  send_id?: string
  to: string[]
  cc?: string[]
  bcc?: string[]
  subject: string
  body?: string
  html_body?: string
  encryption_mode: EncryptionMode
  pre_encrypted_body?: string
  recipient_pubkeys?: Record<string, string>
  in_reply_to?: string
  references?: string[]
  attachments?: AttachmentRequest[]
}

export interface SendEmailResponse {
  status: string
  message_id?: string
  encryption_mode: EncryptionMode
  recipient_results?: {
    email: string
    success: boolean
    encrypted: boolean
    /** Not confirmed: it may have arrived. */
    unknown?: boolean
    /** Not delivered yet: Mail keeps trying. */
    waiting?: boolean
    error?: string
  }[]
  /** Files that were sent but are missing from the sender's copy in Sent. */
  files_not_kept?: number
  /** The message was sent but could not be saved in Sent. */
  sent_copy_missing?: boolean
  error?: string
}

export interface Contact {
  id: string
  email: string
  name?: string
  npub?: string
  notes?: string
  organization?: string
  always_encrypt: boolean
  blocked: boolean
  created_at: string
}

export interface ContactListResponse {
  contacts: Contact[]
  total: number
}

export interface KeyDiscoveryResponse {
  email: string
  npub?: string
  pubkey?: string
  found: boolean
  source?: string
}

export interface UserInfo {
  npub: string
  pubkey: string
  email?: string
  preferred_encryption_mode?: EncryptionMode
}

export interface AuthChallengeResponse {
  challenge_id: string
  challenge: string
  bunker_pubkey?: string
  relay_url?: string
  expires_at: number
}

export interface AuthVerifyResponse {
  token: string
  user_id: string
  expires_at: number
}

// ============================================================================
// Email API (v2 - with encryption support)
// ============================================================================

export interface EmailListParams {
  page?: number
  limit?: number
  direction?: string
  status?: string
  folder?: string
  search?: string
  from?: string
  to?: string
  label?: string    // filter by a single label value
  has_attachment?: boolean
  before?: string   // YYYY-MM-DD or RFC3339
  after?: string    // YYYY-MM-DD or RFC3339
  starred?: boolean
  unread?: boolean
  in_reply_to?: string
}

export interface EmailStats {
  inbox_unread: number
}

export interface SaveDraftRequest {
  to: string
  cc?: string[]
  subject: string
  body: string
  encryption_mode: 'none' | 'client'
}

export interface SaveDraftResponse {
  id: string
  updated_at: string
}

export interface PurgeRequest {
  delete_auths?: SignedNostrEvent[]
  /** To go on emptying Trash: `before` of the first answer, and the ids kept so far. */
  before?: string
  skip?: string[]
}

/** Answer to deleting for good: messages gone, kept (a file could not be deleted), and not reached yet. */
export interface PurgeResponse {
  deleted: number
  kept: string[]
  remaining: number
  before: string
}

export const emailAPI = {
  list: (params?: EmailListParams) => apiV2.get<EmailListResponse>('/email', { params }),

  // Counts for the nav badges. Registered before /email/{id} on the backend.
  stats: () => apiV2.get<EmailStats>('/email/stats'),

  get: (id: string) => apiV2.get<Email>(`/email/${id}`),

  // Reads a message without marking it read (Inbox protected subjects).
  peek: (id: string) => apiV2.get<Email>(`/email/${id}`, { params: { peek: 1 } }),

  // Backend v2 send route is POST /api/v2/email/send (prefix is /email,
  // singular). Posting to /emails hit no route → 404.
  // Use lib/send-once.ts, which finds out what happened when no answer arrives.
  send: (data: SendEmailRequest) => apiV2.post<SendEmailResponse>('/email/send', data),
  sendState: (id: string) =>
    apiV2.get<{ state: 'sent' | 'pending' | 'unknown' | 'none'; result?: SendEmailResponse }>(`/email/send/${encodeURIComponent(id)}`),

  // Server-side drafts. An encrypted draft's body is a client envelope sealed
  // to the sender (see lib/server-draft.ts); the server refuses plaintext.
  createDraft: (data: SaveDraftRequest) => apiV2.post<SaveDraftResponse>('/email/drafts', data),

  updateDraft: (id: string, data: SaveDraftRequest) => apiV2.put<SaveDraftResponse>(`/email/drafts/${id}`, data),

  delete: (id: string) => apiV2.delete(`/email/${id}`),

  // Trash (R6). ids are URL-encoded as threadAPI already does, so a hostile
  // id can never be read as an extra path segment.
  restore: (id: string) => apiV2.post(`/email/${encodeURIComponent(id)}/restore`, {}),

  // Use lib/trash.ts, which handles files that need the user's signature.
  deleteForever: (id: string, data: PurgeRequest) =>
    apiV2.delete<PurgeResponse>(`/email/${encodeURIComponent(id)}/forever`, { data }),

  emptyTrash: (data: PurgeRequest) => apiV2.delete<PurgeResponse>('/email/trash', { data }),

  // Hard-deletes a draft (DELETE /api/v2/email/drafts/{id}). Distinct from
  // `delete`, which moves a live message to Trash — a draft has no Trash
  // state, so this is the only way to remove one.
  deleteDraft: (id: string) => apiV2.delete(`/email/drafts/${encodeURIComponent(id)}`),

  archive: (id: string) => apiV2.patch(`/email/${id}/archive`, {}),

  markRead: (id: string) => apiV2.patch(`/email/${id}/read`, {}),

  markUnread: (id: string) => apiV2.patch(`/email/${id}/unread`, {}),

  star: (id: string, starred: boolean) => apiV2.patch(`/email/${id}/star`, { starred }),

  move: (id: string, folder: string) => apiV2.patch(`/email/${id}/move`, { folder }),

  addLabel: (id: string, label: string) => apiV2.post(`/email/${id}/labels`, { label }),

  removeLabel: (id: string, label: string) => apiV2.delete(`/email/${id}/labels`, { data: { label } }),

  // Without a limit a lost connection would leave the download waiting forever.
  getAttachment: (emailId: string, attachmentId: string) =>
    apiV2.get<Attachment>(`/email/${emailId}/attachments/${attachmentId}`, { timeout: 120_000 }),

  bulk: (ids: string[], action: string, folder?: string) =>
    apiV2.post('/email/bulk', { ids, action, folder }),
}

// ============================================================================
// Thread (conversation) API — R24-R29
//
// {thread_id} is a UUID; the backend 404s on anything else before any DB
// access. Every id is encodeURIComponent-ed here so a hostile id (a slash, a
// percent-encoded sequence, a quote) can never be read as an extra path
// segment or re-decoded by an intermediary.
// ============================================================================

export const threadAPI = {
  list: (params?: EmailListParams) =>
    apiV2.get<ThreadListResponse>('/email', { params: { ...params, group: 'thread' } }),

  get: (threadId: string) =>
    apiV2.get<ThreadResponse>(`/email/thread/${encodeURIComponent(threadId)}`),

  // Reads a conversation without marking its messages read.
  peek: (threadId: string) =>
    apiV2.get<ThreadResponse>(`/email/thread/${encodeURIComponent(threadId)}`, { params: { peek: 1 } }),

  markRead: (threadId: string) =>
    apiV2.patch(`/email/thread/${encodeURIComponent(threadId)}/read`, {}),

  markUnread: (threadId: string) =>
    apiV2.patch(`/email/thread/${encodeURIComponent(threadId)}/unread`, {}),

  archive: (threadId: string) =>
    apiV2.patch(`/email/thread/${encodeURIComponent(threadId)}/archive`, {}),

  // Deletes the named messages; `remaining` counts any others left in it.
  delete: (threadId: string, ids: string[]) =>
    apiV2.delete<{ remaining: number }>(`/email/thread/${encodeURIComponent(threadId)}`, { data: { ids } }),
}

// ============================================================================
// Contact API
// ============================================================================

export const contactAPI = {
  list: (limit = 50, offset = 0) =>
    api.get<ContactListResponse>('/contacts', { params: { limit, offset } }),

  get: (id: string) => api.get<Contact>(`/contacts/${id}`),

  add: (data: Partial<Contact>) => api.post<Contact>('/contacts', data),

  update: (id: string, data: Partial<Contact>) =>
    api.put<Contact>(`/contacts/${id}`, data),

  delete: (id: string) => api.delete(`/contacts/${id}`),

  search: (query: string) =>
    api.get<ContactListResponse>('/contacts', { params: { search: query } }),
}

// ============================================================================
// Key Discovery API
// ============================================================================

export const keyAPI = {
  discover: (email: string) =>
    api.get<KeyDiscoveryResponse>('/keys/discover', { params: { email } }),

  getMyKey: () => api.get<UserInfo>('/keys/mine'),
}

// ============================================================================
// Auth API
// ============================================================================

// NOTE: the former `authAPI` export was REMOVED 2026-08-17. It defined five
// endpoints — /auth/nip46/start, /auth/nip46/verify, /auth/nip46/connect,
// /auth/nip07/verify, /auth/session — of which the backend registers none.
// It had no callers anywhere in the app: real auth goes
// through BackendAuthProvider (/auth/challenge, /auth/verify, /auth/token-info)
// in @cloistr/ui. Dead code that reads like the auth path is worse than none:
// it was the first place investigation landed when SSO appeared to fail
// silently, and it cost a wrong root cause before the call graph was checked.
// ============================================================================
// Unified Address API
// ============================================================================

export const addressAPI = {
  // Get user's unified address
  get: () => api.get<{
    npub: string
    email?: string
    local_part?: string
    display_name?: string
    has_address: boolean
    verified: boolean
  }>('/address'),

  // Register a unified address
  register: (localPart: string, displayName: string) =>
    api.post<{
      email: string
      local_part: string
      verified: boolean
    }>('/address/register', {
      local_part: localPart,
      display_name: displayName,
    }),

  // Check if a local part is available
  checkAvailability: (localPart: string) =>
    api.get<{ available: boolean }>('/address/check', {
      params: { local_part: localPart },
    }),
}

// ============================================================================
// Encryption Capability API
// ============================================================================

export const encryptionAPI = {
  // Get user's encryption capabilities
  getCapabilities: () =>
    api.get<{
      npub: string
      /** 'server' is a choice made before that way was taken out. */
      preferred_mode: EncryptionMode | 'server'
    }>('/encryption/capabilities'),

  // Set preferred encryption mode
  setPreferredMode: (mode: EncryptionMode) =>
    api.post('/encryption/preferred-mode', { mode }),
}
