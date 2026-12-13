import { describe, expect, it, vi } from 'vitest'
import { normalizePatch, saveConfigPatch, summarizeSaveErrors } from './configSave'

describe('normalizePatch', () => {
  it('keeps exactly the keys it was given, so the backend validates only those', () => {
    expect(Object.keys(normalizePatch({ addon_port: 7000 }))).toEqual(['addon_port'])
    expect(Object.keys(normalizePatch({ providers: [] }))).toEqual(['providers'])
  })

  it('trims strings at any depth', () => {
    expect(normalizePatch({ addon_base_url: ' http://x ', providers: [{ host: ' news.example ' }] }))
      .toEqual({ addon_base_url: 'http://x', providers: [{ host: 'news.example' }] })
  })

  it('sends a precondition exactly as stored, while still trimming the values it guards', () => {
    const stored = [{ name: ' Alpha ', url: 'https://a.example.com/manifest.json ' }]
    const patch = normalizePatch({ subtitle_providers: stored, subtitle_providers_expect: stored })
    expect(patch.subtitle_providers).toEqual([{ name: 'Alpha', url: 'https://a.example.com/manifest.json' }])
    expect(patch.subtitle_providers_expect).toEqual(stored)
  })

  it('clamps numeric settings into range, with a fallback for non-numbers', () => {
    expect(normalizePatch({ keep_log_files: 500 }).keep_log_files).toBe(50)
    expect(normalizePatch({ keep_log_files: 'abc' }).keep_log_files).toBe(9)
    expect(normalizePatch({ session_ttl_minutes: 0 }).session_ttl_minutes).toBe(1)
    expect(normalizePatch({ library_max_items: 3 }).library_max_items).toBe(10)
    expect(normalizePatch({ memory_limit_mb: '' }).memory_limit_mb).toBe(0)
  })
})

describe('summarizeSaveErrors', () => {
  it('names list entries from the patch that was sent', () => {
    const patch = { providers: [{ name: 'Eweka' }, { host: 'news.example' }] }
    expect(summarizeSaveErrors({ 'providers.1.host': 'connection refused' }, patch)).toBe('news.example: connection refused')
    expect(summarizeSaveErrors({ 'providers.0.host': 'auth failed' }, patch)).toBe('Eweka: auth failed')
  })

  it('never names a subtitle provider by its URL, which holds a secret', () => {
    const url = 'https://subs.example.com/apikey=SECRET-123/manifest.json'
    const patch = { subtitle_providers: [{ name: '', url }, { name: 'Named', url }] }
    const errors = { 'subtitle_providers.0.url': 'Must be an https:// manifest URL', 'subtitle_providers.1.url': 'Duplicate' }
    const summary = summarizeSaveErrors(errors, patch)
    expect(summary).toBe('Subtitle provider 1: Must be an https:// manifest URL | Named: Duplicate')
    expect(summary).not.toContain('SECRET')
    expect(summarizeSaveErrors({ 'indexers.0.url': 'bad url' }, { indexers: [{ url: 'https://idx.example.com' }] })).toBe('https://idx.example.com: bad url')
  })

  it('falls back to a numbered label and to the bare message', () => {
    expect(summarizeSaveErrors({ 'indexers.2.url': 'bad url' }, {})).toBe('Indexer 3: bad url')
    expect(summarizeSaveErrors({ addon_port: 'Port in use' }, {})).toBe('Port in use')
  })

  it('spells out two problems and counts the rest', () => {
    const errors = { a: 'one', b: 'two', c: 'three', d: 'one' }
    expect(summarizeSaveErrors(errors)).toBe('one | two | +1 more')
  })
})

describe('saveConfigPatch', () => {
  it('sends the normalized patch', async () => {
    const sendCommand = vi.fn().mockResolvedValue({ message: 'Saved.' })
    await saveConfigPatch(sendCommand, { keep_log_files: 99 })
    expect(sendCommand).toHaveBeenCalledWith('save_config', { keep_log_files: 50 })
  })

  it('rethrows a refusal with the summary and the field errors', async () => {
    const refusal = Object.assign(new Error('Validation failed'), { fieldErrors: { 'providers.0.host': 'down' }, status: 400 })
    const sendCommand = vi.fn().mockRejectedValue(refusal)
    const error = await saveConfigPatch(sendCommand, { providers: [{ name: 'Eweka' }] }).catch((e) => e)
    expect(error.summary).toBe('Eweka: down')
    expect(error.fieldErrors).toEqual({ 'providers.0.host': 'down' })
    expect(error.status).toBe(400)
  })
})
