// @vitest-environment jsdom
import { afterEach, describe, expect, it } from 'vitest'
import { cleanup, render, screen, within } from '@testing-library/react'
import { AppRail } from '@/components/AppRail'
import { SiteHeader } from '@/components/SiteHeader'

const accountMenuProps = { theme: 'system', onThemeChange: () => {}, onNavigate: () => {}, onLogout: () => {} }

// The rail renders twice (desktop rail, mobile tab bar); the first is enough.
function sectionLink(name) {
  return within(screen.getAllByRole('navigation', { name: 'Sections' })[0]).getByRole('link', { name })
}

describe('AppRail', () => {
  afterEach(cleanup)

  it('marks the section of the active page', () => {
    render(<AppRail activePage="indexers" accountMenuProps={accountMenuProps} />)
    expect(sectionLink('Sources').getAttribute('aria-current')).toBe('page')
    expect(sectionLink('Overview').getAttribute('aria-current')).toBeNull()
  })

  it('links a section to the page last open in it', () => {
    const { rerender } = render(<AppRail activePage="dashboard" accountMenuProps={accountMenuProps} />)
    expect(sectionLink('Streams').getAttribute('href')).toBe('#streams')

    rerender(<AppRail activePage="filters" accountMenuProps={accountMenuProps} />)
    rerender(<AppRail activePage="dashboard" accountMenuProps={accountMenuProps} />)
    expect(sectionLink('Streams').getAttribute('href')).toBe('#filters')
  })

  it('remembers the view inside a page too', () => {
    const { rerender } = render(<AppRail activePage="statistics" activeHash="statistics/providers" accountMenuProps={accountMenuProps} />)
    rerender(<AppRail activePage="indexers" activeHash="indexers" accountMenuProps={accountMenuProps} />)
    expect(sectionLink('Overview').getAttribute('href')).toBe('#statistics/providers')
  })
})

describe('SiteHeader', () => {
  afterEach(cleanup)

  it("lists the active section's pages and marks the current one", () => {
    render(<SiteHeader activePage="filters" accountMenuProps={accountMenuProps} />)
    const tabs = within(screen.getByRole('navigation', { name: 'Streams pages' })).getAllByRole('link')
    expect(tabs.map((tab) => tab.textContent)).toEqual(['Streams', 'Search plans', 'Filters', 'Formatting', 'Metadata', 'Subtitles'])
    expect(tabs[2].getAttribute('aria-current')).toBe('page')
  })

  it('links the Account page with or without a named account', () => {
    const { rerender } = render(<SiteHeader activePage="general" />)
    expect(screen.getByRole('link', { name: 'Account' }).getAttribute('href')).toBe('#account')
    rerender(<SiteHeader activePage="general" hasAccount />)
    expect(screen.getByRole('link', { name: 'Account' }).getAttribute('href')).toBe('#account')
  })

  // The rail marks the section and the tabs the page, so the header shows no
  // title; the h1 stays for screen readers.
  it('keeps the section title for screen readers only', () => {
    render(<SiteHeader activePage="general" />)
    expect(screen.getByRole('heading', { level: 1, name: 'System' }).className).toContain('sr-only')
  })

  // Phones reach theme and logout from the Account page instead.
  it('has no account menu in the header', () => {
    render(<SiteHeader activePage="general" hasAccount />)
    expect(screen.queryByRole('button', { name: 'Open account menu' })).toBeNull()
  })
})
