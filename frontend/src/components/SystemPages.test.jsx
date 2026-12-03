// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render } from '@testing-library/react'

// Capture the onPersist SystemPage hands its section, without rendering the
// whole General form.
let captured
vi.mock('@/components/GeneralSettingsSection', () => ({
  GeneralSettingsSection: (props) => { captured = props; return null },
}))
vi.mock('@/components/IntegrationsSettingsSection', () => ({ IntegrationsSettingsSection: () => null }))
vi.mock('@/components/AdvancedSettingsSection', () => ({ AdvancedSettingsSection: () => null }))

const { SystemPage } = await import('@/components/SystemPages')

describe('SystemPage', () => {
  afterEach(cleanup)

  it('saves the card patch as given and reports success', async () => {
    const sendCommand = vi.fn().mockResolvedValue({ message: 'Saved. Search cache cleared.' })
    const toast = { show: vi.fn(), clear: vi.fn() }
    render(<SystemPage page="general" config={{}} sendCommand={sendCommand} saveStatus={{}} toast={toast} />)
    await captured.onPersist({ addon_port: 7001 }, 'addon')
    expect(sendCommand).toHaveBeenCalledWith('save_config', { addon_port: 7001 })
    expect(toast.show).toHaveBeenLastCalledWith({ type: 'success', message: 'Addon saved. Search cache cleared.' })
  })

  it('reports a refusal and rethrows it, so the field reverts', async () => {
    const refusal = Object.assign(new Error('Validation failed'), { fieldErrors: { addon_port: 'Port already in use' } })
    const sendCommand = vi.fn().mockRejectedValue(refusal)
    const toast = { show: vi.fn(), clear: vi.fn() }
    render(<SystemPage page="general" config={{}} sendCommand={sendCommand} saveStatus={{}} toast={toast} />)
    await expect(captured.onPersist({ addon_port: 80 }, 'addon')).rejects.toBeTruthy()
    expect(toast.show).toHaveBeenLastCalledWith({ type: 'error', message: 'Addon not saved: Port already in use' })
  })
})
