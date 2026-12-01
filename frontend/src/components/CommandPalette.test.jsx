// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { CommandPalette } from '@/components/CommandPalette'

function Harness(props) {
  const [open, setOpen] = useState(false)
  return <CommandPalette open={open} onOpenChange={setOpen} onThemeChange={() => {}} {...props} />
}

const options = () => screen.getAllByRole('option').map((option) => option.textContent)

describe('CommandPalette', () => {
  afterEach(cleanup)

  it('opens on Ctrl+K and lists pages without actions', () => {
    render(<Harness onNavigate={() => {}} />)
    expect(screen.queryByRole('combobox')).toBeNull()

    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    expect(screen.getByRole('combobox')).toBeTruthy()
    expect(options().some((text) => text.startsWith('Indexers'))).toBe(true)
    expect(options().some((text) => text.startsWith('Theme:'))).toBe(false)
  })

  it('finds a page by a setting keyword and navigates with Enter', () => {
    const onNavigate = vi.fn()
    render(<Harness onNavigate={onNavigate} />)
    fireEvent.keyDown(window, { key: 'k', metaKey: true })

    const input = screen.getByRole('combobox')
    fireEvent.change(input, { target: { value: 'tmdb' } })
    expect(options()).toHaveLength(1)
    fireEvent.keyDown(input, { key: 'Enter' })

    expect(onNavigate).toHaveBeenCalledWith('metadata')
    expect(screen.queryByRole('combobox')).toBeNull()
  })

  it('moves the selection with the arrow keys and runs actions', () => {
    const onThemeChange = vi.fn()
    render(<Harness onNavigate={() => {}} onThemeChange={onThemeChange} />)
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })

    const input = screen.getByRole('combobox')
    fireEvent.change(input, { target: { value: 'theme' } })
    fireEvent.keyDown(input, { key: 'ArrowDown' })
    expect(screen.getAllByRole('option')[1].getAttribute('aria-selected')).toBe('true')
    fireEvent.keyDown(input, { key: 'Enter' })

    expect(onThemeChange).toHaveBeenCalledWith('dark')
  })
})
