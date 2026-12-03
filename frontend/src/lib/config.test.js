import { describe, expect, it } from 'vitest'
import { saveErrorMessage } from './config'

describe('saveErrorMessage', () => {
  it('prefers the named summary over the request message', () => {
    expect(saveErrorMessage({ summary: 'Provider "Eweka": refused', message: 'Validation failed' })).toBe('Provider "Eweka": refused')
    expect(saveErrorMessage({ message: 'Validation failed' })).toBe('Validation failed')
    expect(saveErrorMessage(null, 'fallback')).toBe('fallback')
  })
})
