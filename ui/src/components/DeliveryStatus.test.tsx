// @vitest-environment jsdom
import { afterEach, expect, it } from 'vitest'
import { cleanup, render } from '@testing-library/react'
import DeliveryStatus from './DeliveryStatus'

afterEach(cleanup)

it('says for each recipient whether Mail still tries', () => {
  const { container } = render(
    <DeliveryStatus of={[
      { email: 'bob@a.test', trying_until: '2027-01-02T10:00:00Z' },
      { email: 'eve@b.test', error: 'their mail server refused it: No such user' },
      { email: 'joe@c.test', unknown: true, error: 'It may have arrived' },
    ]} />,
  )
  const lines = Array.from(container.querySelectorAll('li'), (l) => l.textContent)
  expect(lines[0]).toMatch(/^Not delivered yet to bob@a.test\. We keep trying until /)
  expect(lines[1]).toBe('Not delivered to eve@b.test: their mail server refused it: No such user')
  expect(lines[2]).toBe('Not confirmed for joe@c.test: It may have arrived')
})

it('says nothing about a message everybody has', () => {
  expect(render(<DeliveryStatus />).container.innerHTML).toBe('')
})
