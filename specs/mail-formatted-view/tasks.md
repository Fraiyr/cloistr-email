Status: REQUIREMENTS DRAFT
Owner: cloistr-mail
Tier: c
Signed-requirements:
Signed-design:

# Formatted view: tasks

Rule: an item is checked ONLY with an `Evidence:` line naming what was run
and what came back. An item left unchecked carries a `Blocked:` line.

Owner of every item: cloistr-mail.

1. [ ] `ui/src/lib/message-html.ts` with `message-html.test.ts` (R5, R6, R8,
   R9). Blocked: operator signature.
2. [ ] `ui/src/components/MessageBody.tsx` with `MessageBody.test.tsx`;
   EmailPage uses it (R1-R4, R7, R10). Blocked: item 1.
3. [ ] Check the app's own CSP allows the srcdoc frame (`ui/nginx.conf`).
   Blocked: item 2.
4. [ ] Hostile sample set sent between the test accounts; Chromium check
   that no remote request leaves before "Show images", nothing runs, links
   open in a new tab without Referer. Blocked: item 2.
5. [ ] cloistr-audit review. Blocked: item 4.
6. [ ] Live re-check after deploy at 390 px and 1400 px. Blocked: item 5.
7. [ ] The Mail app page sends no Content-Security-Policy at all (found
   2026-12-29: `curl -sI https://email.cloistr.xyz/` has none; the policy
   in `k8s/ingress.yaml` is not what is served). Add one in the deployment
   (cloistr-config); it must keep `img-src https:` available to the message
   frame, because a srcdoc frame inherits the parent's policy, or "Show
   images" stops working. Separate from items 1-6 (cloistr-audit,
   2026-12-29). Blocked: needs its own design and a cloistr-config MR.
