import { describe, expect, it } from 'vitest'
import { checkDraft, emptyDraft, health, senderFor, serverAccess, toConfig, toDraft } from './config'

describe('channel config', () => {
  it('names what is missing or malformed', () => {
    expect(checkDraft('imap', { ...emptyDraft('imap'), port: '99999' })).toEqual({ host: 'required', port: 'port', username: 'required', password: 'required' })
    expect(checkDraft('smtp', { address: 'no address', password: 'twelve-chars' })).toEqual({ address: 'email' })
    expect(checkDraft('escl', { url: '192.0.2.1' })).toEqual({ url: 'url' })
  })
  it('keeps the stored password unless a new one was typed', () => {
    const old = { host: 'imap.example.org', port: 993, username: 'a', hasPassword: true, later: 1 }
    const sent = { host: 'imap.example.org', port: 993, username: 'a', later: 1 }
    const draft = toDraft('imap', old)
    expect(checkDraft('imap', draft, old)).toEqual({})
    expect(toConfig('imap', draft, old)).toEqual(sent)
    expect(toConfig('imap', { ...draft, password: ' secret ' }, old)).toEqual({ ...sent, password: ' secret ' })
  })
  it('wants the password again for another server', () => {
    const old = { host: 'imap.example.org', port: 993, username: 'a', hasPassword: true }
    const draft = { ...toDraft('imap', old), host: 'mail.example.org' }
    expect(checkDraft('imap', draft, old)).toEqual({ password: 'again' })
    expect(checkDraft('imap', { ...draft, password: 'x' }, old)).toEqual({})
    expect(checkDraft('imap', { ...draft, password: 'x', certSha256: 'abc', sinceDays: '-1' }, old)).toEqual({ certSha256: 'cert', sinceDays: 'days' })
  })
  it('sends the switch for our own network only when it is on', () => {
    const old = { url: 'http://192.0.2.1', allowLocal: true }
    expect(toConfig('escl', toDraft('escl', old), old)).toEqual(old)
    expect(toConfig('escl', { ...toDraft('escl', old), allowLocal: '' }, old)).toEqual({ url: 'http://192.0.2.1' })
  })
  it('leaves the password to the server or to known senders', () => {
    const address = 'scan@post.example.org'
    expect(checkDraft('smtp', { address })).toEqual({})
    expect(toConfig('smtp', { address })).toEqual({ address, allowedSenders: [], generatePassword: true })
    expect(toConfig('smtp', { address, allowedSenders: '*@example.org' })).toEqual({ address, allowedSenders: ['*@example.org'], password: '' })
    expect(toConfig('smtp', { address, allowedSenders: '*@example.org' }, { hasPassword: true })).toEqual({ address, allowedSenders: ['*@example.org'] })
    expect(checkDraft('smtp', { address, allowedSenders: '*@example.org' })).toEqual({})
    expect(checkDraft('smtp', { address, password: 'eleven-char' })).toEqual({ password: 'short' })
  })
  it('turns lines into a list and lowers addresses', () => {
    expect(toConfig('smtp', { address: ' Scan@Example.org ', password: 'twelve-chars', allowedSenders: 'a@example.org\n *@example.net, ' })).toEqual({ address: 'scan@example.org', password: 'twelve-chars', allowedSenders: ['a@example.org', '*@example.net'] })
  })
  it('does not guess the mail server', () => {
    expect(serverAccess({ address: 'scan@example.org' })).toBeNull()
    expect(serverAccess({ smtpHost: 'mail.example.org', smtpPort: 465, smtpSecurity: 'tls' })).toEqual({ host: 'mail.example.org', port: '465', security: 'tls' })
  })
  it('names a sender that the channel accepts', () => {
    const address = 'scan@post.example.org'
    expect(senderFor({ address })).toBe(address)
    expect(senderFor({ address, allowedSenders: ['*@post.example.org'] })).toBe(address)
    expect(senderFor({ address, allowedSenders: ['*@example.org', 'printer@example.org'] })).toBe('printer@example.org')
    expect(senderFor({ address, allowedSenders: ['*@example.org'] })).toBeNull()
  })
  it('reports a disabled channel as off even after an error', () => {
    expect(health({ enabled: false, lastError: 'x', lastOkAt: null })).toBe('off')
    expect(health({ enabled: true, lastError: 'x', lastOkAt: '2026-01-01T00:00:00Z' })).toBe('error')
  })
})
