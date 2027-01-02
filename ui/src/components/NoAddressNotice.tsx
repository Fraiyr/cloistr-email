import { useQuery } from '@tanstack/react-query'
import { resolveServiceUrl } from '@cloistr/ui'
import { addressAPI } from '../lib/api'

/** Who the message is from; without an address, that nothing can be sent. */
export default function NoAddressNotice() {
  const { data } = useQuery({ queryKey: ['own-address'], queryFn: () => addressAPI.get() })
  if (data?.data?.has_address && data.data.email) {
    return <p className="mb-3 text-sm text-cloistr-text-muted break-all">From: {data.data.email}</p>
  }
  if (data?.data?.has_address !== false) return null
  return (
    <div role="alert" className="mb-4 flex flex-wrap items-center gap-3 px-4 py-3 bg-cloistr-warning/10 border border-cloistr-warning/40 rounded-lg text-sm">
      <span className="flex-1">You need a Cloistr address before you can send mail. You choose it in Me.</span>
      <a
        href={resolveServiceUrl('identity')}
        className="min-h-[44px] px-4 inline-flex items-center border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition"
      >
        Choose an address
      </a>
    </div>
  )
}
