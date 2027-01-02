import { useLocation, useNavigate } from 'react-router-dom'

interface Undelivered {
  email: string
  why?: string
  /** Not confirmed: it may have arrived. */
  unknown?: boolean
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
  const { undelivered: missed = [], filesNotKept = 0 } =
    (location.state as { undelivered?: Undelivered[]; filesNotKept?: number } | null) ?? {}
  if (!missed.length && !filesNotKept) return null
  const unknown = missed.filter((m) => m.unknown)
  const refused = missed.filter((m) => !m.unknown)
  return (
    <div role="alert" className="mx-4 mb-2 p-3 bg-cloistr-error/10 border border-cloistr-error/40 rounded-lg text-sm text-cloistr-text">
      {refused.length > 0 && (
        <>
          <p className="font-medium">Your message did not reach everyone:</p>
          <People of={refused} />
          <p className="mt-1">It is in Sent. To try them again, open it there and forward it to them only.</p>
        </>
      )}
      {unknown.length > 0 && (
        <>
          <p className={`font-medium ${refused.length > 0 ? 'mt-3' : ''}`}>We could not confirm that your message arrived:</p>
          <People of={unknown} />
        </>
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
