import { describe, expect, it } from 'vitest'
import { listDate } from './list-date'

const now = new Date(2026, 11, 30, 9, 44)
const at = (...a: [number, number, number, number, number]) => listDate(new Date(...a).toISOString(), now)

describe('listDate', () => {
  it('shows a time only for the same calendar day', () => {
    expect(at(2026, 11, 30, 0, 5)).toMatch(/12:05|00:05/)
    expect(at(2026, 11, 29, 16, 55)).toBe('Yesterday') // 17 hours ago
    expect(at(2026, 11, 29, 0, 5)).toBe('Yesterday') // 33 hours ago
  })
  it('then the weekday, then the date, with the year when it is another one', () => {
    expect(at(2026, 11, 28, 23, 0)).toBe(new Date(2026, 11, 28).toLocaleDateString([], { weekday: 'short' }))
    expect(at(2026, 11, 23, 12, 0)).not.toMatch(/2026/)
    expect(at(2025, 11, 23, 12, 0)).toMatch(/2025/)
  })
})
