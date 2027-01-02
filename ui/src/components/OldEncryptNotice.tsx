import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Link } from 'react-router-dom'
import { encryptionAPI } from '../lib/api'
import { ENCRYPT_NOTICE_SEEN, readPref, writePref } from '../lib/account-prefs'

// Settings had a box "Always encrypt emails by default". Nothing ever read it.
const OLD_BOX = 'email_default_encrypt'

/**
 * Tells somebody who had ticked that box, once, that it did nothing. Who ticked
 * it is not recorded, so on a shared browser each account is told.
 */
export default function OldEncryptNotice({ inSettings = false }: { inSettings?: boolean }) {
  const [due, setDue] = useState(() => localStorage.getItem(OLD_BOX) === 'true' && readPref(ENCRYPT_NOTICE_SEEN) === null)
  const { data } = useQuery({
    queryKey: ['encryption-capabilities'],
    queryFn: () => encryptionAPI.getCapabilities(),
    enabled: due,
  })
  // Whose messages do start encrypted has nothing to put right.
  if (!due || data?.data?.preferred_mode !== 'none') return null

  const seen = () => {
    try {
      writePref(ENCRYPT_NOTICE_SEEN, '1')
    } catch {
      // Not stored: shown again next time.
    }
    setDue(false)
  }
  const action = 'min-h-[44px] px-3 flex items-center border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition'
  return (
    <div role="status" className="p-3 bg-cloistr-warning/10 border border-cloistr-warning/40 rounded-lg text-sm text-cloistr-text">
      <p>
        “Always encrypt emails by default” was ticked in this browser, but that box did nothing. Messages went out
        without encryption unless you chose it for that message.
      </p>
      <div className="mt-2 flex flex-wrap items-center gap-3">
        {inSettings ? (
          <span>To start new messages encrypted, choose an encryption method below and save.</span>
        ) : (
          <Link to="/settings" className={action}>Choose how new messages start</Link>
        )}
        <button type="button" onClick={seen} className={action}>Got it</button>
      </div>
    </div>
  )
}
