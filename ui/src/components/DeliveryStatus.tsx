import type { NotDelivered } from '../lib/api'

/** On a sent message: who has not got it, and whether Mail still tries. */
export default function DeliveryStatus({ of }: { of?: NotDelivered[] }) {
  if (!of?.length) return null
  return (
    <ul className="my-3 p-3 bg-cloistr-warning/10 border border-cloistr-warning/40 rounded-lg text-sm text-cloistr-text space-y-1 break-words">
      {of.map((r) => (
        <li key={r.email}>
          {r.trying_until
            ? `Not delivered yet to ${r.email}. We keep trying until ${new Date(r.trying_until).toLocaleString()}.`
            : `${r.unknown ? 'Not confirmed for' : 'Not delivered to'} ${r.email}: ${r.error}`}
        </li>
      ))}
    </ul>
  )
}
