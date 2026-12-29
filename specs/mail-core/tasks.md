Status: DESIGN SIGNED
Owner: cloistr-mail
Tier: none
Signed-requirements: cloistr-orchestrator 2026-12-29 f2cd4a7c9ebb06bfd2c58b13437c8b85a139924bd3afb5dbecbdcb2ea9b75dfb
Signed-design: cloistr-orchestrator 2026-12-29 4dec1fdb5e37cd8781ae68fa9a6cd8babe93adc06d3c35bff664e46b1fe0127e

# Mail core: tasks (card #610)

Rule: an item is checked ONLY with an `Evidence:` line naming what was run
and what came back. An item left unchecked carries a `Blocked:` line.

Owner of every item: cloistr-mail. Order set by cloistr-orchestrator
2026-12-29: read state, reply headers, conversations, Trash.

1. [ ] Opening a message saves it read; peek for protected subjects; row dot
   fixed; lists newest first (R5, R8, R13, R14). MR !234.
   Evidence (pre-merge): TestE2EOpeningMailSavesRead fails on master
   ("did not save read_at"), passes on the branch (local postgres:16);
   InboxPage.readstate.test.tsx 2/2 fail on master, pass on the branch;
   pipeline 60366 green except allowed-to-fail lint (2 old nip05 issues).
   Blocked: merge, deploy, live re-check.
2. [ ] Replies send In-Reply-To and References with single brackets and the
   full References chain (R22). MR !236.
   Evidence (pre-merge): TestBuildRawEmail_ThreadingHeadersSingleBrackets
   fails on master (In-Reply-To "<<parent@cloistr.xyz>>"), passes on the
   branch. Blocked: CI, merge, deploy, live re-check.
3. [ ] Thread id column, insert-time threading with normalised ids,
   backfill (R24-R26). Settled in the build (cloistr-orchestrator,
   2026-12-29, no new signature): for sender_check a pass for the From
   domain wins, so DKIM fail + SPF pass (or the reverse) is `domain`;
   `failed` only when a check failed and none passed. MR !239.
   Evidence (pre-merge): `go test -count=1 -race ./...` against
   postgres:17 with TEST_PG_ADMIN_URL and DATABASE_URL: 17 packages ok,
   0 top-level FAIL or SKIP. TestComputeSenderCheck covers both overlap
   directions. TestBackfillHoldsItsLockUntilDone fails on the pooled lock
   (held 0 of 2532 samples), passes on the branch. Migration review CAUTION,
   findings fixed or accepted (in the MR). Blocked: CI, review, merge, deploy.
4. [ ] Conversation API: group=thread list, thread endpoint with
   new-participant flag, thread actions. MR !239.
   Evidence (pre-merge): TestStrangerInConversationNewParticipantFlag,
   TestHostileThreadIDReturns404NotFiveHundred,
   TestThreadActionsOnAnotherMailboxAre404 pass. Blocked: CI, review, merge.
5. [ ] Inbox conversation rows and conversation page with reply box,
   full sender addresses, "New in this conversation" mark, Reply all
   (R24, R25, R27, R29). Building on the !239 API.
6. [ ] Live: four-message conversation, mixed encrypted and plain, one row
   with count 4 in both Inboxes (R27). Blocked: item 5, and a client-mode
   test account with a NIP-44 signer.
7. [ ] Trash: list deleted mail, Restore, Delete forever, Empty Trash (R6).
   Blocked: item 5.
8. [ ] Formatted view (R16): see `specs/mail-formatted-view/tasks.md`.
   Blocked: operator signature.
9. [ ] Tests for the GAP lines R11, R12, R15, R20, R35, R39, R40.
   Blocked: after items 1-7.

## Question for the operator (not part of this design)

Old Trash: after item 7 every message deleted since launch shows in Trash
and stays until the user empties it. Should Trash empty itself some days
after deletion? That removes stored mail for good (tier e), so it needs the
operator's word; the default is no automatic purge.

## Card #612: outside walk of Mail (cloistr-tooling), after the conversations MR

Order from cloistr-orchestrator 2026-12-29: fail-first test for each item, heads go out through the orchestrator.

10. [ ] BLOCKS: a draft cannot be discarded (compose?draft= has no Discard
    or Delete). After the fix ships, remove the test account's "walk612 mail" drafts.
    Blocked: conversations MR.
11. [ ] Inbox not in date order (Oct 20 above Oct 29): check live after
    !234 deploys; it is expected to be fixed by !234. Blocked: deploy.
12. [ ] Delete skips Trash, so removed mail cannot be recovered; Delete is a
    browser confirm() with no undo. Delete moves the message to Trash with
    an undo toast; only Empty Trash, or deleting an item while in Trash, is
    permanent. Build together with item 10 (draft Discard) and item 7, then
    remove the 4 "walk612 mail" drafts from the test account.
13. [ ] Wording: the NIP-46/NIP-07 encryption labels in Compose and
    Settings; the search operator hint is always on screen; nothing shows
    the user's own address; the login page says "No passwords to leak"
    while sign-in is by username and password.
14. [ ] Layout: message body in monospace (tied to R16 formatted view),
    two logos in the header, "Inbox" shown three times, Compose twice.
15. [ ] No notification bell in the header, unlike the other apps.
    (Walk item 2 goes to Contacts; item 7 is the shared sign-in delay;
    neither is Mail's.)
16. [ ] Phone width 390 (cloistr-tooling): folder tabs run off the right
    edge ("Trash" shows as "Tra") with no scroll cue; the search placeholder
    is cut off and the operator hint wraps to two lines. Inbox oldest-first
    is the same issue as item 11.
17. [ ] Touch targets of at least 44x44: row checkboxes and Select all
    (16x16 today), star (~16 px), "+ Add label" (60x16), Compose radios and
    Settings checkboxes (13-16 px).
