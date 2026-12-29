Status: DESIGN SIGNED
Owner: cloistr-mail
Tier: none
Signed-requirements: cloistr-orchestrator 2026-12-29 f2cd4a7c9ebb06bfd2c58b13437c8b85a139924bd3afb5dbecbdcb2ea9b75dfb
Signed-design: cloistr-orchestrator 2026-12-29 4dec1fdb5e37cd8781ae68fa9a6cd8babe93adc06d3c35bff664e46b1fe0127e

# Mail core: what Cloistr Mail does, and must keep doing

Baseline spec for the Mail app (mail.cloistr.xyz), written for card #610 on
2026-12-29. It covers what the app does today and what the operator asked for
that day:

> "Mail doesn't automatically mark as read when reading it, emails default to
> plain text rather than formatted (plain text option should be easy to find
> though), I haven't seen what a back and forth thread looks like but we
> definitely need to verify that's working correctly."

The formatted view (HTML mail shown by default) has its own spec,
`specs/mail-formatted-view/`, because it changes how mail written by strangers
is shown and is signed by the operator (tier c). The other specs in this repo
(`runtime-config`, `self-migrate`) are referenced, not repeated.

## Problem

Three things the operator relies on do not work or were never built:
opening a message does not keep it read; HTML mail is hidden behind a link;
and there is no conversation view, so a back and forth is a pile of separate
"Re:" rows. Beyond those, most of the app has no spec, and many visible
behaviours have no test.

## Scope

The signed-in web app (Inbox and other folders, reading, compose, drafts,
contacts, settings, filters), the v2 mail API it calls, and inbound and
outbound SMTP as far as the user can see it.

Out of scope: DNS, DKIM key management, domain administration, the internal
API, sign-in UI owned by the shared `@cloistr/ui` header (named where Mail
depends on it), and the Me app.

## How to read this list

Each line is one testable statement. `Test:` names the test that checks it;
`GAP` means no test checks it. `Live:` is what the walk on mail.cloistr.xyz
saw on 2026-12-29 with the two test accounts: PASS, FAIL (with what was
seen), or NOT CHECKED.

## Requirements

### Session

R1. WHEN a signed-out visitor opens any signed-in route THE SYSTEM SHALL show
the sign-in page. Test: TestEveryRouteChecksItsCaller (server side); UI GAP.
Live: PASS (2026-10-20 walk, MAIL-1).

R2. WHEN the user signs out THE SYSTEM SHALL end the session on Mail's server
before clearing the page. Test: Layout.session.test.tsx.
Live: NOT CHECKED today.

R3. THE SYSTEM SHALL refuse to refresh a session more than 30 days after
sign-in. Test: TestRefreshRefusedPast30DaysFromSignIn. Live: NOT CHECKED.

R4. WHEN the session store cannot be reached THE SYSTEM SHALL answer 503
with a retry hint, never 401. Test: cmd/email/session_lookup_test.go.
Live: NOT CHECKED.

### Mail list

R5. THE Inbox SHALL list received mail newest first, 25 per page, with
Previous and Next. Test: TestListOptionsNewestFirst (order); paging GAP.
Live: FAIL. The Inbox listed mail from 20 October above mail sent minutes
earlier; new mail was on the last page. Fixed in !234.

R6. THE tabs Inbox, Sent, Drafts, Starred, Archive and Trash SHALL each show
the mail of that kind. Test: GAP. Live: Trash FAIL by reading the code (the
list query always excludes deleted mail, so Trash is always empty); others
NOT CHECKED.

R7. AN unread row SHALL look different from a read row (tinted background
and a coloured dot). Test: GAP. Live: PASS (screenshot).

R8. WHEN the user clicks the dot on a row THE SYSTEM SHALL mark an unread
message read and a read message unread. Test:
InboxPage.readstate.test.tsx "marks an unread row read and a read row
unread". Live: FAIL by code (sent the opposite action). Fixed in !234.

R9. THE Inbox menu entry SHALL show the number of unread Inbox messages,
capped at 99+, and that number SHALL equal the unread rows in the Inbox.
Test: Layout.unread.test.tsx, TestE2EUnreadInboxCount. Live: PASS for the
number itself (29 shown, 29 counted).

R10. THE search box SHALL match subject and body and accept from:, to:,
subject:, has:attachment, before:, after:, is:unread, is:read, is:starred.
Test: search-operators.test.ts (parsing); server GAP. Live: PASS for a
subject search.

R11. Selecting rows SHALL allow mark read, mark unread, archive, delete and
move for all selected. Test: GAP. Live: NOT CHECKED.

R12. Loading, empty, and could-not-reach states SHALL look different: a
skeleton while loading, "No emails in <folder>" when empty, and an error
in plain words when the server cannot be reached. Test: GAP.
Live: NOT CHECKED.

### Reading a message

R13. WHEN the user opens a received message, from the list, by direct link,
or from a search result, THE SYSTEM SHALL save it as read, so the list, the
unread count and a reload all show it read. Test:
TestE2EOpeningMailSavesRead (real Postgres), EmailPage.markread.test.tsx
(list and count refresh). Live: FAIL. Opened from the list and by direct
link, the page said "Read 6:55:47 AM" but the server kept the message
unread and the count stayed 29 after a reload. Fixed in !234; to re-check
live after deploy.

R14. Revealing protected subjects in the Inbox ("Show subjects") SHALL NOT
mark those messages read. Test: InboxPage.readstate.test.tsx "reads
protected subjects without marking mail read". Live: NOT CHECKED (needs a
client-encrypted message).

R15. THE message page SHALL show From, To, Cc, date and, for received mail,
when it was read. Test: GAP. Live: PASS (screenshot).

R16. WHEN a message has a formatted (HTML) version THE SYSTEM SHALL show it
formatted by default, with a visible Formatted / Plain text switch.
See `specs/mail-formatted-view/`. Test: GAP. Live: FAIL. The page shows
the plain part and hides the formatted version behind "View HTML version".

R17. A client-encrypted message SHALL open with the user's own key in the
browser, including its protected subject, and the server SHALL never see
the plain text. Test: body-crypto.test.ts, protected-headers.test.ts.
Live: NOT CHECKED today.

R18. Attachments SHALL be listed and download with their original name and
content, decrypted in the browser when the message is client-encrypted.
Test: attachment-crypto.test.ts, TestE2EAttachmentBlossomRoundTrip,
TestE2ESealedAttachments. Live: NOT CHECKED.

R19. A message signed by a sender whose Nostr key matches their address
SHALL show "Verified sender". Test: tests/unit/verify_test.go (server); UI
GAP. Live: NOT CHECKED.

R20. Star, labels, archive and delete on the message page SHALL take effect
and show in the list. Test: GAP. Live: NOT CHECKED.

R21. THE message page SHALL offer Previous and Next within the current list.
GAP (not built; not asked for today). Live: FAIL (no control).

### Conversations

R22. WHEN the user replies, THE SYSTEM SHALL send In-Reply-To with the
parent's Message-ID and References with the parent's References followed by
the parent's Message-ID, each ID in one pair of angle brackets. Test: GAP.
Live: FAIL. In-Reply-To went out as `<<id>>`, References held only the
parent.

R23. WHEN a reply arrives THE SYSTEM SHALL store its In-Reply-To and
References as received. Test: tests/unit/inbound_processor_test.go (stores
the headers). Live: PASS (stored as received, doubled brackets included).

R24. THE Inbox SHALL show one row per conversation, with the number of
messages, the latest sender and date, and unread if any message in it is
unread. Test: GAP. Live: FAIL (not built: each message is its own row).

R25. WHEN the user opens a conversation THE SYSTEM SHALL show all its
messages, sent and received, oldest first, older ones collapsed to sender,
date and first line, the newest open, and a reply box at the end. Test: GAP.
Live: FAIL (not built).

R26. Opening a conversation SHALL mark every message in it read. Test: GAP.

R27. A conversation SHALL hold encrypted and unencrypted messages side by
side; an encrypted one shows "Encrypted" until opened with the user's key.
Test: GAP. Live: NOT CHECKED (both test accounts in mode none).

R28. THE reply SHALL quote the parent under "On <date>, <sender> wrote:",
with "Re:" added once to the subject. Test: email-compose.test.ts.
Live: PASS (four messages, nested quotes, one "Re:").

R29. THE user SHALL be able to Reply all: To = the parent's sender, Cc = the
parent's other recipients, never the user's own address. Test: GAP.
Live: FAIL (no Reply all).

### Compose, drafts, sending

R30. Compose SHALL send to one or more To and Cc recipients, encrypting for
each recipient when the user's mode is client, and offer "Send without
encryption" in plain words when a recipient cannot receive encrypted mail.
Test: ComposePage.cc.test.tsx, ComposePage.cc.crypto.test.ts,
ComposePage.plaintext-fallback.test.tsx, TestCheckClientRecipientsCovered.
Live: NOT CHECKED today.

R31. Compose SHALL save a draft as the user types, and a saved draft SHALL
reopen from Drafts. Test: draft-autosave.test.ts,
ComposePage.serverdraft.test.tsx, TestE2EServerDrafts. Live: NOT CHECKED.

R32. Forward SHALL add "Fwd:" once and include the original below a
forwarded-message line. Test: email-compose.test.ts. Live: NOT CHECKED.

R33. Header injection in any address or subject SHALL be refused. Test:
TestSendEmailV2_RejectsHeaderBreaks, transport/header_injection_test.go.

### Contacts, filters, settings

R34. Contacts SHALL list, add, edit, delete and search. Test:
ContactsPage.test.tsx, internal/api/contacts_test.go. Live: NOT CHECKED.

R35. Filters SHALL apply the user's rules to the list. Test: GAP.
Live: NOT CHECKED.

R36. Settings SHALL save the encryption mode (none, server, client) and the
signature. Test: encryption_preference_test.go, SettingsPage.copy.test.tsx;
signature GAP. Live: NOT CHECKED.

### Inbound and outbound mail

R37. Inbound mail SHALL be accepted for known addresses (including plus
addresses), parsed with its attachments and character set, and stored in
the right mailbox. Test: inbound_attachments_test.go,
body_roundtrip_test.go, plusaddressing_test.go.

R38. Outbound mail SHALL be DKIM-signed and carry a Message-ID. Test:
internal/transport/*_test.go.

### Usability

R39. Every page SHALL work at 390 px and 1400 px wide: no sideways scroll,
every control reachable, touch targets at least 44 px. Test:
Layout.mobileDrawer.test.tsx (drawer only); rest GAP. Live: Inbox PASS at
390 px and 1400 px (screenshots); other pages NOT CHECKED today.

R40. Errors SHALL be in plain words, never a raw server message or code.
Test: GAP. Live: NOT CHECKED.

## Non-goals

- Server-side search over encrypted bodies.
- Grouping by subject alone (it merges unrelated "Hello" messages).
- Remembering "show images" per sender (the formatted-view spec keeps it
  per message).
