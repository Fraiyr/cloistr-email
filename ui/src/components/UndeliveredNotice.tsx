import { useLocation, useNavigate } from 'react-router-dom'

interface Undelivered {
  email: string
  why?: string
}

/** After a send that reached some of the recipients: who did not get it, and what to do. */
export default function UndeliveredNotice() {
  const location = useLocation()
  const navigate = useNavigate()
  const missed = (location.state as { undelivered?: Undelivered[] } | null)?.undelivered
  if (!missed?.length) return null
  return (
    <div role="alert" className="mx-4 mb-2 p-3 bg-cloistr-error/10 border border-cloistr-error/40 rounded-lg text-sm text-cloistr-text">
      <p className="font-medium">Your message was sent, but not to everyone:</p>
      <ul className="mt-1 list-disc pl-5 break-words">
        {missed.map((m) => (
          <li key={m.email}>
            {m.email}{m.why ? `: ${m.why}` : ''}
          </li>
        ))}
      </ul>
      <p className="mt-1">It is in Sent. To try them again, open it there and forward it to them only.</p>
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
