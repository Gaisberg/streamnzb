// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { SubtitlesPage } from '@/components/SubtitlesPage'

const A = { name: 'Alpha', url: 'https://a.example.com/apikey=KEY-A/manifest.json' }
const B = { name: 'Beta', url: 'https://b.example.com/apikey=KEY-B/manifest.json' }

function renderPage(providers, sendCommand = vi.fn().mockResolvedValue({ message: 'Saved.' })) {
  const toast = { show: vi.fn(), clear: vi.fn() }
  const view = (list) => <SubtitlesPage config={{ subtitle_providers: list }} sendCommand={sendCommand} toast={toast} />
  const { rerender } = render(view(providers))
  return { sendCommand, toast, update: (list) => rerender(view(list)) }
}

const lastPatch = (sendCommand) => sendCommand.mock.calls.at(-1)[1]
const openRow = (name) => fireEvent.click(screen.getByRole('button', { name: new RegExp(name) }))
const nameField = () => screen.getByLabelText('Name')
const urlField = () => screen.getByLabelText('Manifest URL')
const fill = (field, value) => fireEvent.change(field, { target: { value } })
const dialog = () => screen.getByRole('dialog')
const saveDialog = () => fireEvent.click(within(dialog()).getByRole('button', { name: 'Save' }))

describe('SubtitlesPage', () => {
  afterEach(cleanup)

  it('shows a configured provider neutrally: nothing checks its health', () => {
    renderPage([A])
    const status = screen.getByText('Configured').previousElementSibling
    expect(status.className).not.toContain('bg-success')
  })

  it('adds a provider by saving the whole list as a patch of this one key', async () => {
    const { sendCommand, toast } = renderPage([A])
    fireEvent.click(screen.getByRole('button', { name: /Add provider/ }))
    fill(nameField(), '  Beta ')
    fill(urlField(), ` ${B.url} `)
    saveDialog()
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(1))
    expect(sendCommand.mock.calls[0][0]).toBe('save_config')
    expect(lastPatch(sendCommand)).toEqual({ subtitle_providers: [A, B] })
    await waitFor(() => expect(toast.show).toHaveBeenCalledWith({ type: 'success', message: 'Subtitle provider "Beta" added.' }))
    expect(JSON.stringify(toast.show.mock.calls)).not.toContain('KEY-')
  })

  it('keeps the stored URL, masked, when only the name is edited', async () => {
    const { sendCommand } = renderPage([A, B])
    openRow('Alpha')
    fireEvent.click(screen.getByRole('button', { name: /Edit provider/ }))
    expect(urlField().getAttribute('type')).toBe('password')
    expect(document.body.textContent).not.toContain('KEY-A')
    fill(nameField(), 'Alpha 2')
    saveDialog()
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(1))
    expect(lastPatch(sendCommand)).toEqual({ subtitle_providers: [{ name: 'Alpha 2', url: A.url }, B] })
  })

  it('removes the confirmed provider after confirmation', async () => {
    const { sendCommand, toast } = renderPage([A, B])
    openRow('Beta')
    fireEvent.click(screen.getByRole('button', { name: /Remove/ }))
    fireEvent.click(within(dialog()).getByRole('button', { name: 'Remove' }))
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(1))
    expect(lastPatch(sendCommand)).toEqual({ subtitle_providers: [A] })
    await waitFor(() => expect(toast.show).toHaveBeenCalledWith({ type: 'success', message: 'Subtitle provider "Beta" removed.' }))
  })

  it('removes the provider that was confirmed even if the list changed meanwhile', async () => {
    const { sendCommand, update } = renderPage([A, B])
    openRow('Beta')
    fireEvent.click(screen.getByRole('button', { name: /Remove/ }))
    update([B, { name: 'Gamma', url: 'https://g.example.com/manifest.json' }]) // Alpha removed elsewhere: Beta moved to index 0
    fireEvent.click(within(dialog()).getByRole('button', { name: 'Remove' }))
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(1))
    expect(lastPatch(sendCommand)).toEqual({ subtitle_providers: [{ name: 'Gamma', url: 'https://g.example.com/manifest.json' }] })
  })

  it('saves an edit to the provider that was opened even if the list was reordered meanwhile', async () => {
    const { sendCommand, update } = renderPage([A, B])
    openRow('Beta')
    fireEvent.click(screen.getByRole('button', { name: /Edit provider/ }))
    update([B, A]) // refreshed while the dialog is open: Beta is now first
    fill(nameField(), 'Beta 2')
    saveDialog()
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(1))
    expect(lastPatch(sendCommand)).toEqual({ subtitle_providers: [{ name: 'Beta 2', url: B.url }, A] })
  })

  it('stops at five providers', () => {
    const five = ['a', 'b', 'c', 'd', 'e'].map((n) => ({ name: n, url: `https://${n}.example.com/manifest.json` }))
    renderPage(five)
    expect(screen.getByRole('button', { name: /Add provider/ }).disabled).toBe(true)
  })

  it('refuses a duplicate or empty entry before sending anything', () => {
    const { sendCommand } = renderPage([A])
    fireEvent.click(screen.getByRole('button', { name: /Add provider/ }))
    saveDialog()
    expect(screen.getAllByText('Name is required').length).toBeGreaterThan(0)
    fill(nameField(), 'alpha')
    fill(urlField(), B.url)
    saveDialog()
    expect(screen.getAllByText('Name is already used by another provider').length).toBeGreaterThan(0)
    expect(sendCommand).not.toHaveBeenCalled()
  })

  it('shows a refused save on its field without the URL', async () => {
    const refusal = Object.assign(new Error('Validation failed'), { fieldErrors: { 'subtitle_providers.1.url': 'Must be an https:// manifest URL' } })
    const { sendCommand, toast } = renderPage([A], vi.fn().mockRejectedValue(refusal))
    fireEvent.click(screen.getByRole('button', { name: /Add provider/ }))
    fill(nameField(), 'Beta')
    fill(urlField(), 'http://b.example.com/apikey=KEY-B/manifest.json')
    saveDialog()
    await waitFor(() => expect(within(dialog()).getAllByText('Must be an https:// manifest URL').length).toBeGreaterThan(0))
    expect(sendCommand).toHaveBeenCalledTimes(1)
    expect(document.body.textContent).not.toContain('KEY-B')
    expect(toast.show).not.toHaveBeenCalledWith(expect.objectContaining({ type: 'success' }))
  })

  it('keeps the list when a removal is refused and says so without the URL', async () => {
    const refusal = Object.assign(new Error('Validation failed'), { fieldErrors: { 'subtitle_providers.0.url': 'Must be an https:// manifest URL' } })
    const { toast } = renderPage([A], vi.fn().mockRejectedValue(refusal))
    openRow('Alpha')
    fireEvent.click(screen.getByRole('button', { name: /Remove/ }))
    fireEvent.click(within(dialog()).getByRole('button', { name: 'Remove' }))
    await waitFor(() => expect(toast.show).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' })))
    expect(JSON.stringify(toast.show.mock.calls)).not.toContain('KEY-A')
    expect(screen.getByText('Alpha')).toBeTruthy()
  })

  // The dialog is for the provider (name and URL) it opened on. If the refreshed list no longer
  // holds exactly that pair, confirming must change nothing: not the same name on another
  // provider, not another position, and no copied credential.
  describe('when the list changes under an open dialog', () => {
    const changes = {
      'its name now belongs to another provider': [{ name: 'Gamma', url: A.url }, { name: 'Alpha', url: B.url }],
      'its URL was rotated elsewhere': [{ name: 'Alpha', url: 'https://a.example.com/apikey=KEY-A2/manifest.json' }, B],
      'it was deleted elsewhere': [B],
    }

    for (const [what, refreshed] of Object.entries(changes)) {
      it(`refuses an edit when ${what}`, async () => {
        const { sendCommand, toast, update } = renderPage([A, B])
        openRow('Alpha')
        fireEvent.click(screen.getByRole('button', { name: /Edit provider/ }))
        update(refreshed)
        fill(nameField(), 'Alpha 2')
        saveDialog()
        await waitFor(() => expect(within(dialog()).getAllByText(/changed or was removed/).length).toBeGreaterThan(0))
        expect(sendCommand).not.toHaveBeenCalled()
        expect(toast.show).not.toHaveBeenCalledWith(expect.objectContaining({ type: 'success' }))
        expect(document.body.textContent).not.toContain('KEY-')
      })

      it(`refuses a removal when ${what}`, async () => {
        const { sendCommand, toast, update } = renderPage([A, B])
        openRow('Alpha')
        fireEvent.click(screen.getByRole('button', { name: /Remove/ }))
        update(refreshed)
        fireEvent.click(within(dialog()).getByRole('button', { name: 'Remove' }))
        await waitFor(() => expect(toast.show).toHaveBeenCalledWith({ type: 'error', message: expect.stringMatching(/^Couldn't remove "Alpha": .*changed or was removed/) }))
        expect(sendCommand).not.toHaveBeenCalled()
        expect(toast.show).not.toHaveBeenCalledWith(expect.objectContaining({ type: 'success' }))
        expect(JSON.stringify(toast.show.mock.calls)).not.toContain('KEY-')
        for (const provider of refreshed) expect(screen.getByText(provider.name)).toBeTruthy()
      })
    }

    it('removes the same provider after a pure reorder', async () => {
      const { sendCommand, update } = renderPage([A, B])
      openRow('Alpha')
      fireEvent.click(screen.getByRole('button', { name: /Remove/ }))
      update([B, A])
      fireEvent.click(within(dialog()).getByRole('button', { name: 'Remove' }))
      await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(1))
      expect(lastPatch(sendCommand)).toEqual({ subtitle_providers: [B] })
    })
  })
})
