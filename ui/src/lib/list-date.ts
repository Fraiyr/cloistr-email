/**
 * When a message in a list was sent: the time today, "Yesterday", the weekday
 * within a week, then the date. Days are calendar days, not spans of 24 hours,
 * or a time from last night would read as one from today.
 */
export function listDate(sent: string, now = new Date()): string {
  const date = new Date(sent)
  const midnight = (d: Date) => new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime()
  // Rounded: a day with a clock change is 23 or 25 hours long.
  const days = Math.round((midnight(now) - midnight(date)) / 86_400_000)
  if (days <= 0) return date.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
  if (days === 1) return 'Yesterday'
  if (days < 7) return date.toLocaleDateString([], { weekday: 'short' })
  const year = date.getFullYear() === now.getFullYear() ? undefined : 'numeric'
  return date.toLocaleDateString([], { month: 'short', day: 'numeric', year })
}
