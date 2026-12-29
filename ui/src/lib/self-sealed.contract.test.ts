/**
 * A draft, and mail to oneself, is sealed to its author alone. The Go server
 * checks these exact files (internal/encryption/attachment_envelope_test.go),
 * so both sides agree on that shape. UPDATE_FIXTURE=1 rewrites them.
 */
import { readFileSync, writeFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import { generateSecretKey, getPublicKey, nip44 } from 'nostr-tools'
import { encryptAttachment, type EnvelopeSigner } from './attachment-crypto'
import { buildServerDraft } from './server-draft'

const dir = '../internal/encryption/testdata/'
const sk = generateSecretKey()
const me = getPublicKey(sk)
const signer = {
  getPublicKey: async () => me,
  nip44Encrypt: async (peer: string, pt: string) => nip44.encrypt(pt, nip44.getConversationKey(sk, peer)),
  nip44Decrypt: async (peer: string, ct: string) => nip44.decrypt(ct, nip44.getConversationKey(sk, peer)),
} as EnvelopeSigner

/** Same fields all the way down, whatever the random values. */
const shape = (v: unknown): unknown =>
  v && typeof v === 'object' ? Object.fromEntries(Object.entries(v).map(([k, x]) => [/^[0-9a-f]{64}$/.test(k) ? 'pubkey' : k, shape(x)])) : typeof v

describe('sealed to the author alone', () => {
  it('draft body and attachment have the shape the server is tested with', async () => {
    const draft = await buildServerDraft({ to: 'bob@example.org', cc: '', subject: 's', body: 'b', encryptionMode: 'client' }, signer)
    const att = await encryptAttachment({ filename: 'a.txt', content_type: 'text/plain', data_base64: btoa('x') }, [me], signer)
    const made = { 'browser_self_sealed_body.json': draft!.body, 'browser_self_sealed_attachment.json': atob(att.data_base64) }
    for (const [file, text] of Object.entries(made)) {
      if (process.env.UPDATE_FIXTURE) writeFileSync(dir + file, text)
      expect(Object.keys(JSON.parse(text).keys)).toEqual([me])
      expect(shape(JSON.parse(text))).toEqual(shape(JSON.parse(readFileSync(dir + file, 'utf8'))))
    }
  })

  it.each([
    ['an error text', async () => 'permission denied'],
    ['the older NIP-04 form', async () => btoa('x'.repeat(120)) + '?iv=' + btoa('y'.repeat(16))],
    ['nothing', async () => undefined],
  ])('a signer that answers %s stops the message with a plain reason', async (_n, nip44Encrypt) => {
    const bad = { ...signer, nip44Encrypt } as unknown as EnvelopeSigner
    await expect(
      buildServerDraft({ to: 'b@x', cc: '', subject: 's', body: 'secret', encryptionMode: 'client' }, bad),
    ).rejects.toThrow(/did not encrypt this message/)
  })
})
