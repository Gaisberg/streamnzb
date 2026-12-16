// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render } from '@testing-library/react'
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
