// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { GeneralSettingsSection } from '@/components/GeneralSettingsSection'
import { IntegrationsSettingsSection } from '@/components/IntegrationsSettingsSection'
import { AdvancedSettingsSection } from '@/components/AdvancedSettingsSection'

// jsdom has no ResizeObserver; the Radix switch measures itself with one.
globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} }

vi.mock('@/api', () => ({ apiFetch: vi.fn(() => new Promise(() => {})) }))

// A reload straight onto a System page renders the section before the first
// config arrives, so it must take a null config without throwing.
describe('settings sections before the config loads', () => {
  afterEach(cleanup)

  for (const [name, Section] of [
    ['General', GeneralSettingsSection],
    ['Integrations', IntegrationsSettingsSection],
    ['Advanced', AdvancedSettingsSection],
  ]) {
    it(`renders ${name} with a null config`, () => {
      expect(() => render(
        <Section initialValues={null} envOverrides={[]} onPersist={vi.fn()} saveStatus={{}} onClearCache={vi.fn()} />,
      )).not.toThrow()
    })
  }
})

describe('library limits', () => {
  afterEach(cleanup)

  it('saves the storage limit on its own', async () => {
    const onPersist = vi.fn().mockResolvedValue({})
    render(<AdvancedSettingsSection initialValues={{ library_max_size_mb: 250 }} envOverrides={[]} onPersist={onPersist} saveStatus={{}} onClearCache={vi.fn()} />)
    const input = screen.getByLabelText(/Max NZB Storage/)
    expect(input.value).toBe('250')
    fireEvent.change(input, { target: { value: '5000' } })
    fireEvent.blur(input)
    await waitFor(() => expect(onPersist).toHaveBeenCalledWith({ library_max_size_mb: 5000 }, 'library'))
  })
})
