// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { ProvidersPage } from '@/components/SourcesPages'

vi.mock('@/api', () => ({ apiFetch: vi.fn().mockResolvedValue([]) }))

const config = {
  providers: [
    { name: 'Eweka', host: 'news.eweka.nl', port: 563, connections: 20, enabled: true },
    { name: 'Backup', host: 'news.backup.example', port: 563, connections: 10, enabled: true },
  ],
  streams: {},
}

function renderPage(sendCommand) {
  const toast = { show: vi.fn(), clear: vi.fn() }
  render(<ProvidersPage config={config} sendCommand={sendCommand} componentHealth={[]} toast={toast} />)
  return toast
}

describe('ProvidersPage', () => {
  afterEach(cleanup)

  it('saves only the providers key, so the backend validates only providers', async () => {
    const sendCommand = vi.fn().mockResolvedValue({ message: 'Saved.' })
    renderPage(sendCommand)
    fireEvent.click(screen.getByRole('switch', { name: 'Backup enabled' }))
    await waitFor(() => expect(sendCommand).toHaveBeenCalled())
    const [command, payload] = sendCommand.mock.calls[0]
    expect(command).toBe('save_config')
    expect(Object.keys(payload)).toEqual(['providers'])
    expect(payload.providers[1].enabled).toBe(false)
  })

  it('names the refused provider and keeps the switch where it was', async () => {
    const refusal = Object.assign(new Error('Validation failed'), { fieldErrors: { 'providers.1.host': 'connection refused' } })
    const sendCommand = vi.fn().mockRejectedValue(refusal)
    const toast = renderPage(sendCommand)
    const toggle = screen.getByRole('switch', { name: 'Backup enabled' })
    fireEvent.click(toggle)
    await waitFor(() => expect(toast.show).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' })))
    const { message } = toast.show.mock.calls.find(([status]) => status.type === 'error')[0]
    expect(message).toContain('Backup: connection refused')
    expect(screen.getByRole('switch', { name: 'Backup enabled' }).getAttribute('aria-checked')).toBe('true')
  })
})
