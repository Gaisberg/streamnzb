// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import Login from '@/components/Login'
import { apiFetch } from '@/api'

vi.mock('@/api', () => ({ apiFetch: vi.fn() }))

const ssoUrl = 'https://nzb.example.com/api/auth/oidc/start'
const failed = 'Single sign-on failed. Try again or use your password.'

describe('Login', () => {
  afterEach(() => {
    cleanup()
    vi.resetAllMocks()
    window.history.replaceState(null, '', '/')
  })

  it('offers single sign-on only when the server does', () => {
    const { rerender } = render(<Login onLogin={vi.fn()} />)
    expect(screen.queryByRole('link', { name: 'Sign in with SSO' })).toBeNull()

    rerender(<Login onLogin={vi.fn()} ssoUrl={ssoUrl} />)
    // A plain link: the browser navigates, and nothing is sent along.
    expect(screen.getByRole('link', { name: 'Sign in with SSO' }).getAttribute('href')).toBe(ssoUrl)
    expect(screen.queryByText(failed)).toBeNull()
    expect(apiFetch).not.toHaveBeenCalled()
  })

  it('reports a failed sign-on once, without the query parameter', () => {
    window.history.replaceState(null, '', '/?sso_error=1#/logs')
    render(<Login onLogin={vi.fn()} ssoUrl={ssoUrl} />)
    expect(screen.getByText(failed)).toBeTruthy()
    expect(window.location.search).toBe('')
    expect(window.location.hash).toBe('#/logs')
  })

  it('keeps the password login next to it', async () => {
    apiFetch.mockResolvedValueOnce({ success: true, user: 'admin' })
    const onLogin = vi.fn()
    render(<Login onLogin={onLogin} ssoUrl={ssoUrl} />)
    fireEvent.change(screen.getByLabelText('Username'), { target: { value: 'admin' } })
    fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'secret' } })
    fireEvent.click(screen.getByRole('button', { name: 'Login' }))
    await waitFor(() => expect(onLogin).toHaveBeenCalledWith('admin', false))
    expect(apiFetch.mock.calls[0][0]).toBe('/api/login')
  })
})
