import { useEffect, useMemo, useState } from 'react'
import { prepareMessageHtml } from '../lib/message-html'

export type BodyView = 'formatted' | 'plain'

export const BODY_VIEW_KEY = 'cloistr-mail:body-view'

/**
 * The frame's sandbox. No allow-scripts: nothing in the message runs. No
 * allow-same-origin: the frame has an opaque origin and cannot reach the app's
 * storage, cookies or DOM. No allow-forms, allow-modals or
 * allow-top-navigation: forms do not submit, dialogs do nothing, the frame
 * cannot move the Mail tab. Popups escape the sandbox so a link opens as an
 * ordinary new tab.
 */
export const MESSAGE_FRAME_SANDBOX = 'allow-popups allow-popups-to-escape-sandbox'

function readView(): BodyView {
  try {
    return localStorage.getItem(BODY_VIEW_KEY) === 'plain' ? 'plain' : 'formatted'
  } catch {
    return 'formatted'
  }
}

function saveView(v: BodyView) {
  try {
    localStorage.setItem(BODY_VIEW_KEY, v)
  } catch {
    // Storage unavailable (private mode): the choice lasts for this page only.
  }
}

interface MessageBodyProps {
  /** Plain-text body (or the decrypted body). */
  text?: string | null
  /** HTML part; pass it only for unencrypted mail. */
  html?: string | null
}

/**
 * A message body: formatted HTML in a sandboxed frame by default, with a
 * Formatted / Plain text switch remembered on this device. Remote images stay
 * blocked until "Show images" for this message.
 */
export default function MessageBody({ text, html }: MessageBodyProps) {
  const hasHtml = !!html && html.trim() !== ''
  const [view, setView] = useState<BodyView>(readView)
  const [remote, setRemote] = useState(false)

  // "Show images" applies to one message only.
  useEffect(() => setRemote(false), [html])

  const prepared = useMemo(() => (hasHtml ? prepareMessageHtml(html as string, { remote }) : null), [hasHtml, html, remote])

  const choose = (v: BodyView) => {
    setView(v)
    saveView(v)
  }

  const plain = text ? (
    <div className="whitespace-pre-wrap break-words text-sm leading-relaxed bg-cloistr-bg-elevated p-4 rounded-lg">{text}</div>
  ) : (
    <div className="text-cloistr-text-muted italic p-4 bg-cloistr-bg-elevated rounded-lg text-sm">[No plain-text version]</div>
  )

  if (!hasHtml || !prepared) return plain

  const btn = (v: BodyView, label: string) => (
    <button
      type="button"
      aria-pressed={view === v}
      onClick={() => choose(v)}
      className={`min-h-[44px] px-4 text-sm transition ${
        view === v ? 'bg-cloistr-primary text-white' : 'bg-cloistr-bg-elevated text-cloistr-text hover:bg-cloistr-bg-hover'
      }`}
    >
      {label}
    </button>
  )

  return (
    <div>
      <div className="flex flex-wrap items-center gap-3 mb-2">
        <div role="group" aria-label="Message view" className="inline-flex rounded-lg overflow-hidden border border-cloistr-border">
          {btn('formatted', 'Formatted')}
          {btn('plain', 'Plain text')}
        </div>
        {view === 'formatted' && prepared.hasRemote && !remote && (
          <p className="flex flex-wrap items-center gap-2 text-sm text-cloistr-text-muted">
            <span>This message has remote images.</span>
            <button
              type="button"
              onClick={() => setRemote(true)}
              className="min-h-[44px] px-3 text-cloistr-primary hover:text-cloistr-primary-hover underline"
            >
              Show images
            </button>
          </p>
        )}
      </div>
      {view === 'formatted' ? (
        <iframe
          key={remote ? 'remote' : 'blocked'}
          title="Message"
          sandbox={MESSAGE_FRAME_SANDBOX}
          referrerPolicy="no-referrer"
          srcDoc={prepared.doc}
          className="w-full border border-cloistr-border rounded-lg bg-white"
          style={{ height: 'max(300px, 70vh)' }}
        />
      ) : (
        plain
      )}
    </div>
  )
}
