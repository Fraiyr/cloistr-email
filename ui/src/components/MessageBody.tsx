import { useState } from 'react'

interface MessageBodyProps {
  /** Plain-text body (or the decrypted body). */
  text?: string | null
  /** HTML part; pass it only for unencrypted mail. */
  html?: string | null
}

/** A message body: the text, with the HTML version folded out on request. */
export default function MessageBody({ text, html }: MessageBodyProps) {
  const [showHtml, setShowHtml] = useState(false)
  return (
    <div>
      {text ? (
        <div className="whitespace-pre-wrap break-words text-sm bg-cloistr-bg-elevated p-4 rounded-lg">{text}</div>
      ) : (
        <div className="text-cloistr-text-muted italic p-4 bg-cloistr-bg-elevated rounded-lg text-sm">[No message body]</div>
      )}
      {html && (
        <details className="mt-2" open={showHtml} onToggle={(e) => setShowHtml(e.currentTarget.open)}>
          <summary className="cursor-pointer text-sm text-cloistr-primary hover:text-cloistr-primary-hover min-h-[44px] flex items-center">
            {showHtml ? 'Hide HTML version' : 'View HTML version'}
          </summary>
          {/* sandbox="" also hides the document's height from us, so it is fixed. */}
          {showHtml && (
            <iframe title="HTML email body" sandbox="" srcDoc={html} className="mt-2 w-full border rounded-lg" style={{ height: '300px' }} />
          )}
        </details>
      )}
    </div>
  )
}
