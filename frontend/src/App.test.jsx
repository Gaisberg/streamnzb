// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import App from '@/App'
import { apiFetch } from '@/api'
import { StrictMode } from 'react'

vi.mock('@/api', () => ({
  apiFetch: vi.fn(() => Promise.reject(new Error('Unauthorized'))),
  getApiUrl: (path) => `/nzb${path}`,
  notifySpeedTestProgress: vi.fn(),
  notifyUnauthorized: vi.fn(),
  UNAUTHORIZED_EVENT: 'streamnzb:unauthorized',
}))

// The video player needs browser APIs jsdom lacks, at import time.
vi.mock('@/components/DirectPlayPage', () => ({ DirectPlayPage: () => null }))

const failed = 'Single sign-on failed. Try again or use your password.'

beforeEach(() => {
  vi.stubGlobal('WebSocket', class { static CLOSED = 3; close() {} })
  // The theme follows the system preference, which jsdom does not have.
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  apiFetch.mockReset()
  apiFetch.mockImplementation(() => Promise.reject(new Error('Unauthorized')))
  window.history.replaceState(null, '', '/')
})

// Under a path prefix a visitor without an admin session is normally a stream
// client, so the login screen is skipped.
describe('App under a path prefix', () => {
  it('shows the login screen with the message after a failed single sign-on', async () => {
    window.history.replaceState(null, '', '/nzb/?sso_error=1')
    render(<App />)
    expect(await screen.findByText(failed)).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Login' })).toBeTruthy()
  })

  it('still skips the login screen otherwise', async () => {
    window.history.replaceState(null, '', '/nzb/')
    render(<App />)
    await waitFor(() => expect(screen.queryByText('Verifying session...')).toBeNull())
    expect(screen.queryByRole('button', { name: 'Login' })).toBeNull()
  })
})

describe('App after a failed single sign-on', () => {
  // Strict mode, as the real app: effects run twice on mount there.
  const open = (url) => {
    window.history.replaceState(null, '', url)
    render(<StrictMode><App /></StrictMode>)
  }
  const signedIn = (path) => path === '/api/auth/check'
    ? Promise.resolve({ authenticated: true, username: 'admin' })
    : Promise.resolve({})
  // Ends the session the way Log out does, without the dashboard having to load.
  const endSession = async () => {
    await waitFor(() => expect(screen.queryByText('Verifying session...')).toBeNull())
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Login' })).toBeNull())
    fireEvent(window, new Event('streamnzb:unauthorized'))
    await screen.findByRole('button', { name: 'Login' })
  }

  it('reports it once and drops only its own parameter', async () => {
    open('/nzb/?keep=1&sso_error=1#/logs')
    expect(await screen.findByText(failed)).toBeTruthy()
    expect(window.location.pathname + window.location.search).toBe('/nzb/?keep=1')
    expect(window.location.hash).toMatch(/logs/)
  })

  it('forgets it in a tab that is already signed in', async () => {
    apiFetch.mockImplementation(signedIn)
    open('/?sso_error=1')
    await endSession()
    expect(window.location.search).toBe('')
    expect(screen.queryByText(failed)).toBeNull()
  })

  it('forgets it after a password login', async () => {
    open('/?sso_error=1')
    expect(await screen.findByText(failed)).toBeTruthy()
    apiFetch.mockImplementation((path) => Promise.resolve(path === '/api/login' ? { success: true, user: 'admin' } : {}))
    fireEvent.change(screen.getByLabelText('Username'), { target: { value: 'admin' } })
    fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'secret' } })
    fireEvent.click(screen.getByRole('button', { name: 'Login' }))
    await endSession()
    expect(screen.queryByText(failed)).toBeNull()
  })
})
