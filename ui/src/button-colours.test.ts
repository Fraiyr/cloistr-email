import { readFileSync, readdirSync } from 'node:fs'
import { join } from 'node:path'
import resolveConfig from 'tailwindcss/resolveConfig'
import { expect, it } from 'vitest'
// @ts-expect-error a plain JavaScript file without types
import config from '../tailwind.config.js'

// Tailwind makes no rule for a colour the theme does not have, and says
// nothing about it. White text on such a background is white on white.
it('white text always stands on a colour the theme has', () => {
  const colours = Object.keys(resolveConfig(config).theme.colors)
  const src = join(__dirname)
  const missing: string[] = []
  let seen = 0
  for (const file of readdirSync(src, { recursive: true }) as string[]) {
    if (!file.endsWith('.tsx') || file.includes('.test.')) continue
    for (const line of readFileSync(join(src, file), 'utf8').split('\n')) {
      if (!line.includes('text-white')) continue
      for (const [, colour] of line.matchAll(/\bbg-(cloistr-[a-z-]+)/g)) {
        seen++
        if (!colours.includes(colour)) missing.push(`${file}: bg-${colour}`)
      }
    }
  }
  expect(seen).toBeGreaterThan(0)
  expect(missing).toEqual([])
})
