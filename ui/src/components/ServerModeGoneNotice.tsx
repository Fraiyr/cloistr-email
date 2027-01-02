import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { encryptionAPI } from '../lib/api'
import type { EncryptionMode } from '../lib/nostr'

/**
 * For somebody whose new messages used to start with encryption on our server,
 * which is gone. Shown until they choose: the choice replaces the old one in
 * their account, so it is asked once, whatever browser they use.
 */
export default function ServerModeGoneNotice() {
  const queryClient = useQueryClient()
  const { data } = useQuery({
    queryKey: ['encryption-capabilities'],
    queryFn: () => encryptionAPI.getCapabilities(),
  })
  const choose = useMutation({
    mutationFn: (mode: EncryptionMode) => encryptionAPI.setPreferredMode(mode),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['encryption-capabilities'] }),
  })
  if (data?.data?.preferred_mode !== 'server') return null

  const action = 'min-h-[44px] px-3 flex items-center border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition disabled:opacity-50'
  return (
    <div role="status" className="p-3 bg-cloistr-warning/10 border border-cloistr-warning/40 rounded-lg text-sm text-cloistr-text">
      <p>
        You had chosen encryption on our server for new messages. That way is gone, because our server saw the text for a
        moment. New messages now start encrypted in your browser: only you and the recipient can read them. Messages you
        already have stay readable.
      </p>
      <div className="mt-2 flex flex-wrap items-center gap-3">
        <button type="button" disabled={choose.isPending} onClick={() => choose.mutate('client')} className={action}>
          Keep encrypting, in my browser
        </button>
        <button type="button" disabled={choose.isPending} onClick={() => choose.mutate('none')} className={action}>
          Start without encryption
        </button>
      </div>
      {choose.isError && <p role="alert" className="mt-2">Your choice could not be saved. Try again.</p>}
    </div>
  )
}
