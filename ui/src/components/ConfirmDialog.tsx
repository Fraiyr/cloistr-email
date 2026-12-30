import { Modal } from '@cloistr/ui/components'

interface ConfirmDialogProps {
  open: boolean
  title: string
  message: string
  confirmLabel?: string
  confirming?: boolean
  /** Why the last attempt failed, if it did. */
  error?: string | null
  onConfirm: () => void
  onCancel: () => void
}

/**
 * In-app confirmation dialog for permanent actions (Delete forever, Empty
 * Trash, hard-deleting a draft). Never window.confirm() — this app never
 * blocks the whole tab on a native prompt for something it cannot style or
 * test the same way as everything else.
 *
 * Built on @cloistr/ui's Modal (role="dialog" aria-modal="true" already set
 * by that component) with a custom footer, since ConfirmModal's buttons are
 * not guaranteed to meet this app's 44x44 touch-target convention.
 */
export default function ConfirmDialog({
  open,
  title,
  message,
  confirmLabel = 'Delete forever',
  confirming = false,
  error,
  onConfirm,
  onCancel,
}: ConfirmDialogProps) {
  return (
    <Modal
      isOpen={open}
      onClose={onCancel}
      title={title}
      size="sm"
      footer={
        <div className="flex items-center justify-end gap-2">
          <button
            type="button"
            onClick={onCancel}
            className="min-h-[44px] px-4 py-2 text-sm text-cloistr-text border border-cloistr-border rounded-lg hover:bg-cloistr-bg-hover transition"
          >
            Cancel
          </button>
          <button
            type="button"
            onClick={onConfirm}
            disabled={confirming}
            className="min-h-[44px] px-4 py-2 text-sm text-white bg-cloistr-error rounded-lg hover:opacity-90 disabled:opacity-50 transition"
          >
            {confirming ? 'Deleting…' : confirmLabel}
          </button>
        </div>
      }
    >
      <p className="text-sm text-cloistr-text">{message}</p>
      {error && <p role="alert" className="mt-3 text-sm text-cloistr-error">{error}</p>}
    </Modal>
  )
}
