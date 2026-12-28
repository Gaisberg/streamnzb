// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import App from '@/App'

vi.mock('@/api', () => ({
  apiFetch: vi.fn(() => Promise.reject(new Error('Unauthorized'))),
  getApiUrl: (path) => `/nzb${path}`,
  notifySpeedTestProgress: vi.fn(),
  notifyUnauthorized: vi.fn(),
  UNAUTHORIZED_EVENT: 'streamnzb:unauthorized',
}))

// The video player needs browser APIs jsdom lacks, at import time.
vi.mock('@/components/DirectPlayPage', () => ({ DirectPlayPage: () => null }))

// Under a path prefix a visitor without an admin session is normally a stream
// client, so the login screen is skipped.
describe('App under a path prefix', () => {
  beforeEach(() => {
    vi.stubGlobal('WebSocket', class { static CLOSED = 3; close() {} })
    // The theme follows the system preference, which jsdom does not have.
    vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }))
  })
  afterEach(() => {
    cleanup()
    vi.unstubAllGlobals()
    window.history.replaceState(null, '', '/')
  })

  it('shows the login screen with the message after a failed single sign-on', async () => {
    window.history.replaceState(null, '', '/nzb/?sso_error=1')
    render(<App />)
    expect(await screen.findByText('Single sign-on failed. Try again or use your password.')).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Login' })).toBeTruthy()
  })

  it('still skips the login screen otherwise', async () => {
    window.history.replaceState(null, '', '/nzb/')
    render(<App />)
    await waitFor(() => expect(screen.queryByText('Verifying session...')).toBeNull())
    expect(screen.queryByRole('button', { name: 'Login' })).toBeNull()
  })
})
