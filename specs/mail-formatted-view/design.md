Status: REQUIREMENTS DRAFT
Owner: cloistr-mail
Tier: c
Signed-requirements:
Signed-design:

# Formatted view: design

## How it works

A new component `ui/src/components/MessageBody.tsx` replaces the body block
in `ui/src/routes/EmailPage.tsx` (the `<pre>` plain body and the
"View HTML version" `<details>`, lines ~411-456 on master 4fb6cf6e).

```
<MessageBody text={email.body} html={email.is_encrypted ? undefined : email.html_body} />
```

- No `html`: plain text as today, no switch (R4).
- With `html`: a segmented switch "Formatted | Plain text" (two buttons,
  `aria-pressed`, 44 px). The choice is stored in localStorage
  `cloistr-mail:body-view` = `formatted` | `plain`; default `formatted`
  (R1-R3).

### The frame (R5, R8, R9)

```
<iframe
  title="Message"
  sandbox="allow-popups allow-popups-to-escape-sandbox"
  referrerpolicy="no-referrer"
  srcdoc={prepared}
/>
```

- No `allow-scripts`: nothing in the message runs. No `allow-same-origin`:
  the frame has an opaque origin, so it cannot read the app's storage,
  cookies or DOM, even if a later change added scripts.
- No `allow-forms`, `allow-modals`, `allow-top-navigation*`: forms do not
  submit, alert/confirm do nothing, the frame cannot move the Mail tab.
- `allow-popups` + `allow-popups-to-escape-sandbox`: a link opens a normal
  new tab (a sandboxed new tab breaks ordinary sites).

### Preparing the HTML (`ui/src/lib/message-html.ts`)

`prepareMessageHtml(html, { remote: boolean }) -> { doc: string, hasRemote: boolean }`,
pure, using `DOMParser` (no script runs while parsing a
`text/html` document this way):

1. Remove `<script>`, `<meta http-equiv="refresh">`, `<base>`, and any
   existing `<meta http-equiv="Content-Security-Policy">` is left as is
   (extra policies can only restrict further).
2. Every `<a href>`: set `target="_blank"` and
   `rel="noopener noreferrer"`. Add `<base target="_blank">` for anchors
   added by CSS or odd markup.
3. Insert first in `<head>`:
   - `<meta http-equiv="Content-Security-Policy" content="...">` with
     `default-src 'none'; style-src 'unsafe-inline'; img-src data: cid:;
     font-src data:; media-src 'none'; form-action 'none'` and, when
     `remote` is true, `img-src data: cid: https:` and `font-src data: https:`.
     This is what blocks tracking pixels and CSS `url()` backgrounds (R6).
   - `<meta name="referrer" content="no-referrer">`.
   - A small stylesheet: `body{margin:0;padding:12px;overflow-wrap:anywhere;font:14px/1.5 system-ui}`,
     `img{max-width:100%;height:auto}`, `table{max-width:100%}` (R10).
4. `hasRemote` is true when any `src`, `srcset`, `background`, `poster`,
   inline `style` or `<style>` text references `http:` / `https:` / `//`.
   It drives the "This message has remote images. Show images" line (R7);
   pressing it re-prepares with `remote: true` for this message only.

### Height (R10)

The frame has an opaque origin and no scripts, so the app cannot measure its
content. The frame gets `height: max(300px, 70vh)`, width 100%, and scrolls
inside. That is one scroll region at 1400 px for most mail; on a phone it
fills the screen under the header.

## What plugs in where

- `ui/src/routes/EmailPage.tsx`: swap the body block for `MessageBody`.
- `ui/src/lib/message-html.ts` (new), `ui/src/components/MessageBody.tsx`
  (new).
- Server: none. `html_body` is already returned only for unencrypted mail
  stored in mode none (`internal/email/service.go` `htmlBodyFor`).
- CSP of the app itself (`ui/nginx.conf`): `frame-src` must allow
  `about:srcdoc`; check before shipping (srcdoc frames inherit the parent's
  policy for some directives).

## Tests

- `message-html.test.ts`: script removed; meta refresh removed; anchors get
  target and rel; CSP meta is first in head and blocks remote images unless
  `remote`; `hasRemote` true for `<img src=https>`, `srcset`, `style="background:url(https:...)"`,
  `<style>@import url(https:...)`; false for data: and cid:.
- `MessageBody.test.tsx`: formatted by default when HTML exists; switch
  toggles and is remembered across renders; no switch without HTML; frame
  sandbox attribute is exactly `allow-popups allow-popups-to-escape-sandbox`.
- Live: a hostile sample set sent between the test accounts (script,
  onerror handler, meta refresh, remote pixel, CSS background, form posting
  out, `javascript:` link) and checked in Chromium: no request leaves for
  the remote hosts until "Show images", nothing runs, links open in a new
  tab without a Referer header. cloistr-audit repeats this.

## Rejected

- **Sanitise with DOMPurify and render inline in the app's DOM.** One
  sanitiser bug and stranger HTML runs with the app's origin and session.
  The sandboxed frame keeps a sanitiser mistake harmless. Sanitising is
  still done (step 1) as a second layer, but it is not the boundary.
- **`allow-same-origin` to measure the height.** Gives the frame the app's
  origin; with any script path it can read the session. Height is not worth
  that.
- **Sandbox with `allow-scripts` and a postMessage height reporter.** Runs
  sender script in the frame; rejected for the same reason.
- **Proxy remote images through Mail's server.** Hides the reader's IP but
  still tells the sender the message was opened, adds an open proxy to
  harden, and costs bandwidth. Blocking until asked is simpler and is what
  the operator asked for.
- **Server-side HTML rewriting.** The server would need to parse arbitrary
  HTML on every read; the browser already does this safely in the frame.
- **Remember the plain/formatted choice per sender.** More state for little
  gain; the per-device default plus a one-click switch covers the ask.
