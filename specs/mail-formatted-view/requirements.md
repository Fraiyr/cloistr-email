Status: REQUIREMENTS DRAFT
Owner: cloistr-mail
Tier: c
Signed-requirements:
Signed-design:

# Formatted view: show HTML mail formatted by default, safely

Card #610 part B. Operator, 2026-12-29: "emails default to plain text rather
than formatted (plain text option should be easy to find though)".

Tier c: this makes HTML written by any sender the default view, so the frame
it is shown in is security posture. cloistr-audit reviews the change before
merge.

## Problem

A message with an HTML part opens showing its plain part. The formatted
version is behind a "View HTML version" link under the body. When opened, the
frame is fully sandboxed but loads remote images (tracking pixels) and is
stuck at 300 px high.

## Scope

How the message page shows an unencrypted message that has an HTML part.
Client-encrypted messages are out of scope: the server hands out no HTML for
them, and they keep the current decrypted plain view.

## Acceptance criteria

R1. WHEN a message has an HTML part THE SYSTEM SHALL show it formatted when
the message opens.

R2. THE message SHALL carry a visible two-way switch, "Formatted" and
"Plain text", at the top of the body, reachable by keyboard and at least
44 px tall.

R3. WHEN the user picks a view THE SYSTEM SHALL remember it on this device
and open later messages in that view.

R4. WHEN a message has no HTML part THE SYSTEM SHALL show the plain text and
no switch.

R5. THE formatted view SHALL run no script from the message and SHALL NOT
share the app's origin (no access to the app's storage, cookies or session).

R6. THE formatted view SHALL load no remote resource (images, fonts, CSS
backgrounds, styles) until the user presses "Show images" on that message.
Inline (data: and cid:) images are allowed.

R7. WHEN a message references remote images THE SYSTEM SHALL say so in one
line with a "Show images" button; the choice applies to that message only.

R8. A link in the message SHALL open in a new tab, send no referrer, and
never navigate the Mail tab.

R9. THE formatted view SHALL NOT submit forms, open pop-up dialogs, or
redirect itself (meta refresh).

R10. THE formatted view SHALL be tall enough to read without a box inside a
box at 1400 px, and SHALL NOT scroll sideways at 390 px for mail that fits.

R11. Printing or copying text from the formatted view SHALL work as on any
page (no script needed).

Each criterion is checked by a test named in tasks.md, and R5, R6, R8 and R9
also by cloistr-audit with hostile sample messages.

## Non-goals

- Sanitising HTML on the server; the frame is the boundary.
- Remembering "Show images" per sender.
- An HTML editor in Compose.
