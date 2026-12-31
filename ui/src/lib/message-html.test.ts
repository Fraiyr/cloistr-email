// @vitest-environment jsdom
import { describe, it, expect } from 'vitest'
import { prepareMessageHtml, contentSecurityPolicy } from './message-html'

const parse = (doc: string) => new DOMParser().parseFromString(doc, 'text/html')

describe('prepareMessageHtml', () => {
  it('removes scripts, event handlers, meta refresh, base and embedded documents (R5, R9)', () => {
    const { doc } = prepareMessageHtml(
      `<html><head><meta http-equiv="refresh" content="0;url=https://evil.test/"><base href="https://evil.test/"></head>
       <body><script>alert(1)</script><img src="data:image/png;base64,AA==" onerror="alert(2)">
       <iframe src="https://evil.test/"></iframe><object data="x"></object><embed src="y">
       <div onclick="alert(3)" onmouseover="alert(4)">hi</div><noscript><img src="https://evil.test/ns"></noscript></body></html>`,
      { remote: false },
    )
    const d = parse(doc)
    expect(d.querySelector('script')).toBeNull()
    expect(d.querySelector('meta[http-equiv="refresh"]')).toBeNull()
    expect(d.querySelector('iframe, object, embed, noscript')).toBeNull()
    expect(d.querySelectorAll('base')).toHaveLength(1)
    expect(d.querySelector('base')!.getAttribute('href')).toBeNull()
    expect(d.querySelector('base')!.getAttribute('target')).toBe('_blank')
    for (const el of Array.from(d.querySelectorAll('*'))) {
      for (const a of Array.from(el.attributes)) expect(a.name.startsWith('on')).toBe(false)
    }
    expect(doc).not.toMatch(/alert\(/)
  })

  it('makes links open in a new tab with no referrer, and disarms script links (R8)', () => {
    const { doc } = prepareMessageHtml(
      `<a href="https://example.com/a">a</a><a href=" JaVa&#10;script:alert(1)">b</a><a href="data:text/html,x">c</a><a href="mailto:x@y.z">d</a>`,
      { remote: false },
    )
    const links = Array.from(parse(doc).querySelectorAll('a'))
    expect(links[0].getAttribute('target')).toBe('_blank')
    expect(links[0].getAttribute('rel')).toBe('noopener noreferrer')
    expect(links[1].hasAttribute('href')).toBe(false)
    expect(links[2].hasAttribute('href')).toBe(false)
    expect(links[3].getAttribute('href')).toBe('mailto:x@y.z')
    expect(parse(doc).querySelector('meta[name="referrer"]')!.getAttribute('content')).toBe('no-referrer')
  })

  it('drops form actions (R9)', () => {
    const { doc } = prepareMessageHtml(`<form action="https://evil.test/post" method="post"><input name="p"></form>`, { remote: false })
    expect(parse(doc).querySelector('form')!.hasAttribute('action')).toBe(false)
  })

  it('puts the policy first in head; remote images blocked until asked (R6)', () => {
    const html = `<html><head><style>p{color:red}</style></head><body><img src="https://t.test/pixel.gif"></body></html>`
    const blocked = parse(prepareMessageHtml(html, { remote: false }).doc)
    const first = blocked.head.firstElementChild!
    expect(first.tagName).toBe('META')
    expect(first.getAttribute('http-equiv')).toBe('Content-Security-Policy')
    const policy = first.getAttribute('content')!
    expect(policy).toBe(contentSecurityPolicy(false))
    expect(policy).toContain("default-src 'none'")
    expect(policy).toContain('img-src data: cid:')
    expect(policy).not.toContain('https:')
    expect(policy).toContain("form-action 'none'")

    const allowed = parse(prepareMessageHtml(html, { remote: true }).doc).head.firstElementChild!.getAttribute('content')!
    expect(allowed).toContain('img-src data: cid: https:')
    expect(allowed).toContain('font-src data: https:')
    expect(allowed).toContain("default-src 'none'")
  })

  it.each([
    ['img src', '<img src="https://t.test/p.gif">'],
    ['protocol-relative', '<img src="//t.test/p.gif">'],
    ['srcset', '<img src="data:image/png;base64,AA==" srcset="data:x 1x, https://t.test/p2.gif 2x">'],
    ['inline style', '<div style="background:url(\'https://t.test/bg.png\')">x</div>'],
    ['background attribute', '<table background="http://t.test/bg.png"><tr><td>x</td></tr></table>'],
    ['style import', '<style>@import url(https://t.test/a.css);</style>'],
    ['style import string', '<style>@import "https://t.test/a.css";</style>'],
    ['stylesheet link', '<link rel="stylesheet" href="https://t.test/a.css">'],
    ['video poster', '<video poster="https://t.test/p.jpg"></video>'],
  ])('reports remote content: %s (R7)', (_name, html) => {
    expect(prepareMessageHtml(html, { remote: false }).hasRemote).toBe(true)
  })

  it('does not report inline images or ordinary links as remote (R7)', () => {
    const { hasRemote } = prepareMessageHtml(
      '<img src="data:image/png;base64,AA=="><img src="cid:part1@x"><a href="https://example.com/">link</a><div style="color:red">x</div>',
      { remote: false },
    )
    expect(hasRemote).toBe(false)
  })

  it('keeps the readable content (R11)', () => {
    const { doc } = prepareMessageHtml('<p>Hello <b>world</b></p><table><tr><td>cell</td></tr></table>', { remote: false })
    const body = parse(doc).body
    expect(body.textContent).toContain('Hello world')
    expect(body.querySelector('b')!.textContent).toBe('world')
    expect(body.querySelector('td')!.textContent).toBe('cell')
  })
  it('removes every <link>, including preconnect, but still reports remote ones (R6, R7)', () => {
    const { doc, hasRemote } = prepareMessageHtml(
      `<html><head><link rel="preconnect" href="https://track.test/"><link rel="dns-prefetch" href="//track.test">
       <link rel="stylesheet" href="https://track.test/a.css"></head><body><link rel="prefetch" href="https://track.test/p">hi</body></html>`,
      { remote: false },
    )
    expect(parse(doc).querySelectorAll('link')).toHaveLength(0)
    expect(doc).not.toContain('track.test')
    expect(hasRemote).toBe(true)
  })

  it('strips ping from links (R8)', () => {
    const { doc } = prepareMessageHtml('<a href="https://example.com/" ping="https://track.test/p">a</a><area href="https://example.com/" ping="https://track.test/q">', {
      remote: false,
    })
    expect(doc).not.toContain('ping=')
    expect(doc).not.toContain('track.test')
  })

  it('treats SVG links like HTML links, and drops SVG animation (R8)', () => {
    const { doc } = prepareMessageHtml(
      `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink">
         <a href="https://example.com/svg"><text>ok</text></a>
         <a xlink:href="javascript:alert(1)"><text>bad1</text></a>
         <a href="javascript:alert(2)"><text>bad2</text></a>
         <a xlink:href="https://example.com/x"><set attributeName="href" to="javascript:alert(3)"/><animate attributeName="href" values="javascript:alert(4)"/><text>x</text></a>
       </svg>`,
      { remote: false },
    )
    expect(doc).not.toMatch(/javascript:/i)
    expect(doc).not.toMatch(/<set|<animate/i)
    const links = Array.from(parse(doc).getElementsByTagNameNS('http://www.w3.org/2000/svg', 'a'))
    expect(links).toHaveLength(4)
    for (const a of links) {
      expect(a.getAttribute('target')).toBe('_blank')
      expect(a.getAttribute('rel')).toBe('noopener noreferrer')
    }
    expect(links[0].getAttribute('href')).toBe('https://example.com/svg')
    expect(links[3].getAttribute('xlink:href')).toBe('https://example.com/x')
  })
})
