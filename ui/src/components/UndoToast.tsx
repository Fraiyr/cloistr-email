import { useEffect } from 'react'

const DEFAULT_DURATION_MS = 8000

interface UndoToastProps {
  message: string
  onUndo: () => void
  onDismiss: () => void
  durationMs?: number
}

/**
 * A small, local "Undo" toast for destructive-but-reversible actions (Delete
 * -> Trash). @cloistr/ui's ToastProvider has no action slot, so this is a
 * standalone fixed-position toast with its own Undo button, auto-dismissing
 * after `durationMs` (~8s default) unless Undo is clicked first.
 */
export default function UndoToast({
  message,
  onUndo,
  onDismiss,
  durationMs = DEFAULT_DURATION_MS,
}: UndoToastProps) {
  useEffect(() => {
    const timer = setTimeout(onDismiss, durationMs)
    return () => clearTimeout(timer)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [durationMs])

  return (
    <div
      role="status"
      aria-live="polite"
      className="fixed bottom-4 left-1/2 -translate-x-1/2 z-50 flex items-center gap-3 px-4 py-3 bg-cloistr-bg-elevated border border-cloistr-border rounded-lg shadow-lg"
    >
      <span className="text-sm text-cloistr-text">{message}</span>
      <button
        type="button"
        onClick={onUndo}
        className="min-h-[44px] min-w-[44px] px-4 py-2 text-sm font-medium text-cloistr-primary border border-cloistr-primary rounded-lg hover:bg-cloistr-primary/10 transition"
      >
        Undo
      </button>
    </div>
  )
}
