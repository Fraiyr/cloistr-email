import { describe, it, expect } from 'vitest'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'

// A line of the web server says which part of the site answered, and how. The
// address asked for can hold searches, e-mail addresses and ids.
const conf = readFileSync(join(__dirname, '..', 'nginx.conf.template'), 'utf8')

describe('nginx log', () => {
  it('uses its own short format everywhere', () => {
    const format = /log_format less '([^']*)';/.exec(conf)?.[1]
    expect(format).toBe('$time_iso8601 $request_method $log_route $status $request_time')
    const uses = conf.match(/^\s*access_log [^;]*;/gm)!.map((l) => l.trim())
    expect(uses).toContain('access_log /var/log/nginx/access.log less;')
    for (const use of uses) expect(use).toMatch(/ (less|off);$/)
  })

  it('does not write error lines, which quote the request', () => {
    expect(conf.match(/^\s*error_log [^;]*;/gm)!.map((l) => l.trim())).toEqual([
      'error_log /var/log/nginx/error.log crit;',
    ])
  })
})
