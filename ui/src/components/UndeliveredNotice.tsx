import { useLocation, useNavigate } from 'react-router-dom'

interface Undelivered {
  email: string
  why?: string
  /** Not confirmed: it may have arrived. */
  unknown?: boolean
  /** Not yet: Mail keeps trying by itself. */
  waiting?: boolean
}

function People({ of }: { of: Undelivered[] }) {
  return (
    <ul className="mt-1 list-disc pl-5 break-words">
      {of.map((m) => (
        <li key={m.email}>
          {m.email}{m.why ? `: ${m.why}` : ''}
        </li>
      ))}
    </ul>
  )
}

/** After a send with something left to say: who did not surely get it, or which files Sent lacks. */
export default function UndeliveredNotice() {
  const location = useLocation()
  const navigate = useNavigate()
  const { undelivered: missed = [], filesNotKept = 0, copyMissing = false } =
    (location.state as { undelivered?: Undelivered[]; filesNotKept?: number; copyMissing?: boolean } | null) ?? {}
  if (!missed.length && !filesNotKept && !copyMissing) return null
  const unknown = missed.filter((m) => m.unknown)
  const waiting = missed.filter((m) => m.waiting)
  const refused = missed.filter((m) => !m.unknown && !m.waiting)
  // Waiting alone is no fault, and nothing to do about.
  const look = waiting.length === missed.length ? 'bg-cloistr-warning/10 border-cloistr-warning/40' : 'bg-cloistr-error/10 border-cloistr-error/40'
  return (
    <div role="alert" className={`mx-4 mb-2 p-3 border rounded-lg text-sm text-cloistr-text ${look}`}>
      {refused.length > 0 && (
        <>
          <p className="font-medium">Your message did not reach everyone:</p>
          <People of={refused} />
          {!copyMissing && <p className="mt-1">It is in Sent. To try them again, open it there and forward it to them only.</p>}
        </>
      )}
      {unknown.length > 0 && (
        <>
          <p className={`font-medium ${refused.length > 0 ? 'mt-3' : ''}`}>We could not confirm that your message arrived:</p>
          <People of={unknown} />
        </>
      )}
      {waiting.length > 0 && (
        <>
          <p className={`font-medium ${waiting.length < missed.length ? 'mt-3' : ''}`}>Not delivered yet:</p>
          <People of={waiting} />
          <p className="mt-1">We keep trying for two days. You do not need to send it again; if it does not work, you get a message in your inbox.</p>
        </>
      )}
      {copyMissing && (
        <p className={missed.length > 0 ? 'mt-3' : ''}>
          {missed.length > 0 ? 'The message' : 'Your message was sent, but it'} could not be saved in Sent. Do not send it again to
          anyone who has it.
        </p>
      )}
      {filesNotKept > 0 && (
        <p className={missed.length > 0 ? 'mt-3' : ''}>
          {filesNotKept === 1 ? 'One file was' : `${filesNotKept} files were`} sent with your message but could not be
          saved in Sent. Keep your own copy.
        </p>
      )}
      <button
        type="button"
        onClick={() => navigate(location.pathname + location.search, { replace: true, state: null })}
        className="mt-2 min-h-[44px] px-3 border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition"
      >
        Got it
      </button>
    </div>
  )
}
