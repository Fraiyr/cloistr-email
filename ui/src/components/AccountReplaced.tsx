/** Shown instead of the page when another account signed in from another tab. */
export default function AccountReplaced() {
  return (
    <div role="alertdialog" aria-labelledby="account-replaced" className="min-h-screen flex items-center justify-center p-4 bg-cloistr-bg">
      <div className="max-w-md w-full bg-cloistr-bg-elevated border border-cloistr-border rounded-lg p-6">
        <h1 id="account-replaced" className="text-xl font-bold mb-2 text-cloistr-text">Someone else signed in here</h1>
        <p className="text-sm text-cloistr-text mb-2">
          This page belonged to another account, so it has stopped and nothing more is sent from it.
        </p>
        <p className="text-sm text-cloistr-text mb-4">
          If you were writing a message, sign in again with your own account in another tab and come back here: it is still there.
          Continuing with the account that is signed in now closes it. A message without encryption is kept on this device for your next sign-in.
        </p>
        <button
          type="button"
          onClick={() => window.location.replace('/inbox')}
          className="min-h-[44px] px-4 py-2 bg-cloistr-primary text-white rounded-lg hover:bg-cloistr-primary-hover transition text-sm"
        >
          Continue with the account signed in now
        </button>
      </div>
    </div>
  )
}
