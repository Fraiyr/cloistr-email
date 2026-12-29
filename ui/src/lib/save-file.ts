/** How long the browser may take to start reading a saved file. */
export const RELEASE_AFTER_MS = 60_000

/** Hands base64 content to the browser as a download. */
export function saveFile(dataBase64: string, contentType: string | undefined, filename: string): void {
  const bytes = Uint8Array.from(atob(dataBase64), (c) => c.charCodeAt(0))
  const url = URL.createObjectURL(new Blob([bytes], { type: contentType || 'application/octet-stream' }))
  const a = document.createElement('a')
  a.href = url
  a.download = filename
  document.body.appendChild(a)
  a.click()
  a.remove()
  // The click only queues the download. Releasing the content at once, as this
  // did before, can cancel it with no sign to the user.
  setTimeout(() => URL.revokeObjectURL(url), RELEASE_AFTER_MS)
}
