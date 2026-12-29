/**
 * Prepares a message's HTML part for the sandboxed message frame.
 *
 * The frame is the security boundary (no scripts, opaque origin, see
 * MessageBody). This module is the second layer: it strips what should never
 * run or navigate, makes every link open in a new tab without a referrer, and
 * puts a Content-Security-Policy first in the document so nothing remote loads
 * (tracking pixels, CSS backgrounds, fonts) until the reader asks for it.
 *
 * Parsing with DOMParser as text/html runs no script and loads nothing.
 */

export interface PreparedMessageHtml {
  /** Complete document for the frame's srcdoc. */
  doc: string
  /** The message references remote resources (blocked unless `remote`). */
  hasRemote: boolean
}

/** Attributes that may carry a resource URL. */
const URL_ATTRS = ['src', 'srcset', 'background', 'poster', 'data', 'href', 'xlink:href']

/** A remote URL: http:, https: or protocol-relative //host. */
const REMOTE_URL = /^\s*(?:https?:)?\/\//i
/** A remote URL inside CSS: url(...) or @import "...". */
const REMOTE_CSS = /(?:url\(\s*['"]?|@import\s+['"]?)\s*(?:https?:)?\/\//i

/**
 * Elements removed outright: they run code, navigate, embed other documents,
 * or open connections. <link> is here because Chromium opens rel=preconnect
 * and dns-prefetch links without consulting CSP, which would tell the sender
 * the message was opened, and from where, before "Show images".
 */
const DROP_ELEMENTS = 'script, noscript, base, iframe, frame, frameset, object, embed, applet, portal, link'

/**
 * SVG animation elements, matched by local name (SVG names are case
 * sensitive, so a CSS selector misses animateMotion). They can rewrite a
 * link's href after the rewrite below has run.
 */
const DROP_SVG_LOCAL_NAMES = new Set(['animate', 'animatemotion', 'animatetransform', 'set', 'discard'])

/** Elements whose href is a link the reader follows, in HTML or SVG. */
const LINK_LOCAL_NAMES = new Set(['a', 'area'])

export function contentSecurityPolicy(remote: boolean): string {
  return [
    "default-src 'none'",
    "style-src 'unsafe-inline'",
    remote ? 'img-src data: cid: https:' : 'img-src data: cid:',
    remote ? 'font-src data: https:' : 'font-src data:',
    "media-src 'none'",
    "form-action 'none'",
  ].join('; ')
}

const FRAME_STYLE =
  'html{color-scheme:light}' +
  'body{margin:0;padding:12px;overflow-wrap:anywhere;font:14px/1.5 system-ui,sans-serif;background:#fff;color:#111}' +
  'img{max-width:100%;height:auto}' +
  'table{max-width:100%}' +
  'pre{white-space:pre-wrap}'

function srcsetIsRemote(value: string): boolean {
  return value.split(',').some((candidate) => REMOTE_URL.test(candidate.trim()))
}

function isRemoteRef(el: Element, attr: string, value: string): boolean {
  if (attr === 'srcset') return srcsetIsRemote(value)
  // A link's href is navigation, not a resource, except on <link> (stylesheets,
  // icons) and SVG <image>/<use>.
  if (attr === 'href' || attr === 'xlink:href') {
    const tag = el.tagName.toLowerCase()
    if (tag !== 'link' && tag !== 'image' && tag !== 'use') return false
  }
  return REMOTE_URL.test(value)
}

/** A link target that must not stay clickable. */
function isUnsafeHref(href: string): boolean {
  // Browsers ignore whitespace and control characters inside the scheme.
  // eslint-disable-next-line no-control-regex
  const scheme = href.replace(/[\s\u0000-\u001f]+/g, '').toLowerCase()
  return /^(?:javascript|vbscript|data|file):/.test(scheme)
}

export function prepareMessageHtml(html: string, opts: { remote: boolean }): PreparedMessageHtml {
  const doc = new DOMParser().parseFromString(html, 'text/html')
  let hasRemote = false

  // A remote stylesheet or icon is still worth the "remote images" notice,
  // so look before the <link> elements go.
  doc.querySelectorAll('link[href]').forEach((el) => {
    if (REMOTE_URL.test(el.getAttribute('href') || '')) hasRemote = true
  })
  doc.querySelectorAll(DROP_ELEMENTS).forEach((el) => el.remove())
  doc.querySelectorAll('*').forEach((el) => {
    if (DROP_SVG_LOCAL_NAMES.has(el.localName.toLowerCase())) el.remove()
  })
  doc.querySelectorAll('meta[http-equiv]').forEach((el) => {
    // Refresh redirects the frame. An existing CSP is left: an extra policy can
    // only restrict further.
    if ((el.getAttribute('http-equiv') || '').trim().toLowerCase() === 'refresh') el.remove()
  })

  doc.querySelectorAll('*').forEach((el) => {
    for (const { name, value } of Array.from(el.attributes)) {
      const attr = name.toLowerCase()
      // Event handlers, and ping (a link click would report to other hosts).
      if (attr.startsWith('on') || attr === 'ping') {
        el.removeAttribute(name)
        continue
      }
      if (attr === 'style' && REMOTE_CSS.test(value)) hasRemote = true
      if (URL_ATTRS.includes(attr) && isRemoteRef(el, attr, value)) hasRemote = true
    }
  })
  doc.querySelectorAll('style').forEach((el) => {
    if (REMOTE_CSS.test(el.textContent || '')) hasRemote = true
  })

  // Every href, HTML or SVG (href and xlink:href): an unsafe scheme is
  // dropped wherever it appears, and every link opens a new tab with no
  // referrer. [href] selectors miss xlink:href, so walk the elements.
  doc.querySelectorAll('*').forEach((el) => {
    const hrefAttrs = Array.from(el.attributes).filter((a) => {
      const n = a.name.toLowerCase()
      return n === 'href' || n === 'xlink:href'
    })
    if (hrefAttrs.length === 0) return
    for (const a of hrefAttrs) {
      if (isUnsafeHref(a.value)) el.removeAttributeNode(a)
    }
    if (LINK_LOCAL_NAMES.has(el.localName.toLowerCase())) {
      el.setAttribute('target', '_blank')
      el.setAttribute('rel', 'noopener noreferrer')
    }
  })
  doc.querySelectorAll('form[action]').forEach((f) => f.removeAttribute('action'))

  const head = doc.head
  const first = head.firstChild
  const add = (el: Element) => head.insertBefore(el, first)
  const csp = doc.createElement('meta')
  csp.setAttribute('http-equiv', 'Content-Security-Policy')
  csp.setAttribute('content', contentSecurityPolicy(opts.remote))
  const referrer = doc.createElement('meta')
  referrer.setAttribute('name', 'referrer')
  referrer.setAttribute('content', 'no-referrer')
  const base = doc.createElement('base')
  base.setAttribute('target', '_blank')
  const style = doc.createElement('style')
  style.textContent = FRAME_STYLE
  // The policy goes first, before anything in the message that could load.
  add(csp)
  add(referrer)
  add(base)
  add(style)

  return { doc: '<!doctype html>' + doc.documentElement.outerHTML, hasRemote }
}
