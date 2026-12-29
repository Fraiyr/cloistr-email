Status: REQUIREMENTS DRAFT
Owner: cloistr-mail
Tier: none
Signed-requirements:
Signed-design:

# Mail core: tasks (card #610)

Rule: an item is checked ONLY with an `Evidence:` line naming what was run
and what came back. An item left unchecked carries a `Blocked:` line.

Owner of every item: cloistr-mail. Order is worst-for-users first.

1. [ ] Opening a message saves it read; peek for protected subjects; row dot
   fixed; lists newest first (R5, R8, R13, R14). MR !234.
   Evidence (pre-merge): TestE2EOpeningMailSavesRead fails on master
   ("did not save read_at"), passes on the branch (local postgres:16);
   InboxPage.readstate.test.tsx 2/2 fail on master, pass on the branch.
   Blocked: merge, deploy, live re-check.
2. [ ] Replies send In-Reply-To and References with single brackets and the
   full References chain (R22). Bug fix, no sign-off needed. Test: compose
   builds the chain; outbound never doubles brackets; inbound normalises.
   Blocked: not started.
3. [ ] Trash shows deleted mail (R6). Bug fix. Test: list with
   status=deleted returns soft-deleted rows of this mailbox only.
   Blocked: not started.
4. [ ] Formatted view by default, safe frame (R16). Spec
   `specs/mail-formatted-view/`, tier c. Blocked: operator signature, then
   cloistr-audit review before merge.
5. [ ] Thread id column, insert-time threading, backfill (R24-R26).
   Blocked: design signature (cloistr-orchestrator).
6. [ ] Conversation API: group=thread list, thread endpoint, thread actions.
   Blocked: item 5.
7. [ ] Inbox conversation rows and conversation page with reply box,
   Reply all (R24, R25, R27, R29). Blocked: item 6.
8. [ ] Live: four-message conversation, mixed encrypted and plain, one row
   with count 4 in both Inboxes (R27). Blocked: item 7, and a client-mode
   test account with a NIP-44 signer.
9. [ ] Tests for the GAP lines R6, R11, R12, R15, R20, R35, R39, R40.
   Blocked: after items 1-3.
