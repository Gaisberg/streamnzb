// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { ProfilePage } from './ProfilePage'

// The Account page is where phones change the theme and log out: their header
// has no account menu. So these must be here, with or without a named admin.
describe('ProfilePage', () => {
  afterEach(cleanup)

  it('changes the theme from the Appearance card', () => {
    const onThemeChange = vi.fn()
    render(<ProfilePage currentUser="admin" theme="dark" onThemeChange={onThemeChange} onLogout={() => {}} />)

    expect(screen.getByRole('radio', { name: 'Dark' }).getAttribute('aria-checked')).toBe('true')
    fireEvent.click(screen.getByRole('radio', { name: 'Nord' }))
    expect(onThemeChange).toHaveBeenCalledWith('nord')
  })

  it('logs out from the page', () => {
    const onLogout = vi.fn()
    render(<ProfilePage currentUser="admin" theme="dark" onThemeChange={() => {}} onLogout={onLogout} />)

    fireEvent.click(screen.getByRole('button', { name: 'Log out' }))
    expect(onLogout).toHaveBeenCalled()
  })

  it('keeps appearance but drops login settings without a named admin', () => {
    render(<ProfilePage currentUser="legacy" hasAccount={false} theme="system" onThemeChange={() => {}} onLogout={() => {}} />)

    expect(screen.getByText('Appearance')).toBeTruthy()
    expect(screen.queryByText('Password')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Log out' })).toBeNull()
  })
})
