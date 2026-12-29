Status: REQUIREMENTS SIGNED
Owner: cloistr-mail
Tier: none
Signed-requirements: cloistr-orchestrator 2026-12-29 f2cd4a7c9ebb06bfd2c58b13437c8b85a139924bd3afb5dbecbdcb2ea9b75dfb
Signed-design:

# Mail core: design for the parts being built (card #610)

The baseline requirements describe the app as it is. This design covers what
changes: mark as read (R13, R14, R8, R5, already built in !234) and
conversations (R22-R29). The formatted view is in
`specs/mail-formatted-view/design.md`.

## Mark as read (built, !234)

`Service.GetEmail` saved the read time through `UpdateEmail`, whose SQL does
not write `read_at`; the response said read, the row stayed unread. It now
calls `MarkEmailAsRead`. `GET /api/v2/email/{id}?peek=1` reads without
marking (`Service.PeekEmail`), used by the Inbox's "Show subjects". Lists are
sorted newest first (`listOptions` in `internal/api/email_handler.go`).

## Conversations

### What the walk found

See "Live walk, 2026-12-29" at the end; it is the evidence for each choice
below.

### Data: a thread id per message

Migration 015 adds `emails.thread_id TEXT` and an index on
`(mailbox_pubkey, thread_id, created_at)`. Reversible: the down migration
drops the column and index; no existing column changes.

Message-IDs are compared normalised: whitespace trimmed and every leading
`<` and trailing `>` removed, so `<id@host>`, `<<id@host>>` and `id@host`
are one id. Mail stored before !236 holds In-Reply-To and References with
doubled brackets (`<<id@host>>`); normalising on read is what keeps those
existing conversations together, and nothing stored is rewritten. A helper
`normMessageID` in `internal/storage` does this in Go; the backfill and any
SQL comparison use the same rule (`btrim(x, '<> ')` per id).

On insert (`CreateEmail`, both directions), inside the same transaction:

1. Collect the parent IDs: the normalised `in_reply_to` and every ID in
   `references_header`.
2. If any row in the same mailbox has a normalised `message_id` in that set,
   take the `thread_id` of the most recent such row.
3. Otherwise `thread_id` = this row's own normalised `message_id`, or its
   row id when it has none.
4. Children that arrived before their parent: rows in the mailbox whose
   `in_reply_to` equals this message's id and whose `thread_id` is their own
   id are moved to this thread.

Grouping is per mailbox, never across users. Subject is never used to group
(non-goal; unrelated "Hello" mails would merge).

### Strangers placed in a conversation

Message-IDs are not secret: anyone who has received one of the user's
messages, or guesses one, can put it in References and land inside that
conversation. Threading is not blocked for this (normal mailing-list and
forwarding traffic does exactly that); instead the page never lets such a
message pass as one of the participants:

- Every message in the conversation page shows the sender's full address,
  always, not only a display name.
- A received message whose sender address did not appear in the From, To
  or Cc of any earlier message in the conversation is marked "New in this
  conversation: <address>" in the collapsed line and the expanded header.
  `participants_before` is computed by the thread endpoint, so the mark is
  the same on every device.
- Reply all uses the parent's addresses, so a newcomer is included only
  when the user replies to the newcomer's own message, and the recipients
  are shown before sending.

Existing rows: a backfill pass on start (`BackfillThreads`, idempotent,
rows with `thread_id IS NULL`, oldest first, batches of 500) applies the same
rule. Until it finishes, reads use `COALESCE(thread_id, id)`, so an
unfilled row is a conversation of one, which is what users see today.

### API

- `GET /api/v2/email?folder=INBOX&group=thread` returns one row per
  conversation that has at least one message in the folder: the newest
  message's fields plus `thread_id`, `message_count` (all messages in the
  mailbox's thread, sent included), `unread_count`, and `participants`
  (distinct senders, newest first, at most 3). Paging and sort are by the
  newest message. Without `group=thread` the list is unchanged.
- `GET /api/v2/email/thread/{thread_id}` returns every message of the thread
  in this mailbox, sent and received, oldest first, in the same shape as
  `GET /email/{id}` minus attachments' content. It marks the received ones
  read (R26) and accepts `peek=1`.
- `PATCH /api/v2/email/thread/{thread_id}/{read|unread|archive}` and
  `DELETE` apply to all messages in the thread in this mailbox.

### Replies (R22, R29)

`ComposePage` builds `in_reply_to` = parent `message_id` and `references` =
the parent's references followed by the parent's `message_id`
(RFC 5322 3.6.4), all normalised. Outbound (`smtp.go`) wraps each ID in one
pair of brackets and never doubles them.

Reply all: To = parent's sender; Cc = parent's To and Cc minus the user's
own addresses and minus the sender; shown before sending.

### UI

- Inbox (`InboxPage.tsx`) asks for `group=thread`. A row shows the newest
  sender (or "me, Alice" for mixed), the count when above 1 ("4"), the
  subject without repeated Re:, the newest date, and the unread look if
  `unread_count > 0`. Its dot marks the whole conversation.
- Opening a row goes to `/conversations/:threadId` (new route,
  `ConversationPage.tsx`). `/emails/:id` keeps working and redirects to its
  conversation when the message has more than one sibling.
- The page lists messages oldest first. All but the newest are collapsed to
  one line: sender, date, first line of text (or "Encrypted message" for
  client-encrypted ones, R27). Clicking expands; "Expand all" at the top.
  Each expanded message uses the same body as the message page (plain or
  formatted per the formatted-view spec; encrypted ones show the decrypt
  control).
- At the end: a reply box (Reply / Reply all, body, Send). It reuses the
  compose send path, so encryption mode and the "Send without encryption"
  choice work as in Compose. Expanding to full Compose stays available.
- 390 px: collapsed lines truncate with ellipsis; the reply box sits at the
  end of the page, not fixed.

### Trash (R6)

Built after conversations (order set by cloistr-orchestrator).

- The Trash tab lists this mailbox's messages with `deleted_at` set,
  newest deletion first. The list query stops adding `deleted_at IS NULL`
  when `status=deleted` is asked; every other list keeps it.
- "Restore" (row and message page) clears `deleted_at`, sets status back to
  active and leaves `folder` as it was, so the message goes back where it
  was deleted from (Inbox, Sent, Archive).
- "Delete forever" (row, message page, and "Empty Trash" for all) removes
  the row and its attachments' stored blobs after a confirm that says it
  cannot be undone. Only messages already in Trash can be deleted forever.
- Old Trash: everything deleted since launch was only marked deleted, so on
  release all of it appears in Trash at once. Nothing is removed
  automatically by this change; the user empties it. An automatic purge
  (for example 30 days after deletion) is irreversible deletion of stored
  mail, tier e, and is not part of this design; it is listed as a question
  for the operator.
- Conversations: deleting a conversation moves all its messages to Trash;
  Trash lists messages singly.

### Tests

- Storage (real Postgres, `DATABASE_URL`): ids stored as `<<id>>` group with
  `<id>` and `id`; reply joins the parent's thread;
  reply by References only joins; child-before-parent is joined when the
  parent arrives; another mailbox with the same Message-ID is not joined;
  backfill gives the same result as insert-time threading.
- API: `group=thread` counts and unread counts; thread endpoint order and
  read marking; peek leaves unread.
- API: a received message from an address new to the thread is flagged;
  one from an earlier participant is not.
- Trash: deleted mail lists; restore returns it to its folder; delete
  forever removes row and blobs and refuses mail not in Trash; another
  mailbox's Trash is never visible.
- UI: conversation page collapse/expand, full address on every message,
  "New in this conversation" mark, reply box sends `in_reply_to` and
  the full references chain, Reply all recipients, Inbox row count.
- Live: four-message back and forth between the test accounts, mixed
  encrypted and plain, both Inboxes show one row with count 4.

## Rejected

- **Group by normalised subject.** Simple, but merges unrelated mail and
  splits threads whose subject changed. Used by no serious client as the
  primary key.
- **Compute threads in the browser from the page of messages.** A page holds
  25 messages; threads cross pages and folders (sent replies live in Sent).
  The server must group.
- **A separate `threads` table.** Needs its own counters kept in step with
  every move, read and delete. A column plus an index answers every query
  above with one GROUP BY.
- **JWZ full algorithm with dummy containers.** Handles broken clients
  better, but this mailbox's mail is mostly ours; the parent lookup plus the
  child-before-parent step covers real traffic. Can be added later behind
  the same column.
- **Thread across mailboxes (one thread for both users).** Leaks one user's
  mail metadata into another's view; each mailbox threads its own copies.

## Live walk, 2026-12-29

Two test accounts, four messages, both directions; message 1 sent by API,
messages 2-4 with the page's own Reply button. Both accounts in mode none
(plain). Run by `tests/wv/mail610-conv.spec.ts` (cloistr-app-audit, branch
wv4/mail), deleted afterwards.

| Check | Seen |
|---|---|
| Replies arrive | PASS: all four arrived within seconds |
| Subject | PASS: "Re:" added once, not repeated on later replies |
| Quoting | PASS: each reply quotes the parent under "On <date>, <sender> wrote:", nested |
| Message-ID stored | stored with its angle brackets, e.g. `<id@host>` |
| In-Reply-To on the wire | FAIL: `<<id@host>>`, brackets doubled (the UI sends the stored ID with brackets, outbound wraps it again) |
| References on the wire | FAIL: only the parent (`<<id>>`), not the chain; message 4 does not reference message 1 |
| Inbox grouping | FAIL: 2 separate rows in each Inbox for the 4-message conversation; no count, no conversation page |
| Reply all | FAIL: no control |
| Encrypted and plain mixed | NOT CHECKED: needs a client-mode account with a NIP-44 signer in the browser; to run once conversations are built |
| External address | NOT CHECKED: no test mailbox outside Cloistr; not written to real people |

The doubled brackets are a bug on their own (other mail programs will not
thread our replies) and are fixed before the conversation view, in its own
MR.
