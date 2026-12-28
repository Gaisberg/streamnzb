// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { JellyfinQuickConnect } from '@/components/JellyfinQuickConnect'
import { apiFetch } from '@/api'

vi.mock('@/api', () => ({ apiFetch: vi.fn() }))

const found = {
  request_id: 'req-7',
  reported: { client: 'Findroid', device: 'Pixel 8', device_id: 'px-1', version: '0.15' },
}

const lookupPath = '/api/jellyfin/quick-connect/lookup'
const approvePath = '/api/jellyfin/quick-connect/approve'

const renderPanel = () => render(<JellyfinQuickConnect stream="living-room" />)
const typeCode = (value) => fireEvent.change(screen.getByLabelText('Code'), { target: { value } })
const bodyOf = (call) => JSON.parse(call[1].body)
const lookUp = async () => {
  fireEvent.click(screen.getByRole('button', { name: 'Look up' }))
  await screen.findByRole('button', { name: 'Authorize for living-room' })
}

describe('JellyfinQuickConnect', () => {
  afterEach(() => { cleanup(); vi.resetAllMocks() })

  it('looks a code up, shows what the device reports, and authorizes it for the stream', async () => {
    apiFetch.mockResolvedValueOnce(found).mockResolvedValueOnce({ success: true })
    renderPanel()

    const lookup = screen.getByRole('button', { name: 'Look up' })
    expect(lookup.disabled).toBe(true)
    typeCode('123 45')
    expect(lookup.disabled).toBe(true)
    typeCode('123 456')
    expect(screen.getByLabelText('Code').value).toBe('123456')
    expect(lookup.disabled).toBe(false)

    await lookUp()
    expect(apiFetch).toHaveBeenCalledTimes(1)
    expect(apiFetch.mock.calls[0][0]).toBe(lookupPath)
    expect(apiFetch.mock.calls[0][1].method).toBe('POST')
    expect(bodyOf(apiFetch.mock.calls[0])).toEqual({ code: '123456' })
    expect(screen.getByText(/Findroid on Pixel 8/)).toBeTruthy()
    expect(screen.getByText(/Version 0\.15/)).toBeTruthy()
    // Nothing is approved by looking.
    expect(apiFetch).toHaveBeenCalledTimes(1)

    fireEvent.click(screen.getByRole('button', { name: 'Authorize for living-room' }))
    await screen.findByRole('status')
    expect(apiFetch.mock.calls[1][0]).toBe(approvePath)
    // The approval names the request that was looked at, and the stream.
    expect(bodyOf(apiFetch.mock.calls[1])).toEqual({ code: '123456', request_id: 'req-7', stream: 'living-room' })
    expect(screen.getByRole('status').textContent).toContain('living-room')
    expect(screen.queryByRole('button', { name: /Authorize for/ })).toBeNull()
    expect(screen.getByLabelText('Code').value).toBe('')
  })

  it('locks the code while a lookup or an approval is in flight', async () => {
    let finishLookup
    let finishApproval
    apiFetch
      .mockReturnValueOnce(new Promise((resolve) => { finishLookup = resolve }))
      .mockReturnValueOnce(new Promise((resolve) => { finishApproval = resolve }))
    renderPanel()
    const input = screen.getByLabelText('Code')
    typeCode('123456')
    fireEvent.click(screen.getByRole('button', { name: 'Look up' }))

    // The device shown must be the one the code named, so the code cannot change
    // under a lookup that has not answered yet.
    await waitFor(() => expect(input.disabled).toBe(true))
    finishLookup(found)
    fireEvent.click(await screen.findByRole('button', { name: 'Authorize for living-room' }))
    await waitFor(() => expect(input.disabled).toBe(true))
    finishApproval({ success: true })
    await screen.findByRole('status')

    expect(bodyOf(apiFetch.mock.calls[1])).toEqual({ code: '123456', request_id: 'req-7', stream: 'living-room' })
    expect(input.disabled).toBe(false)
  })

  it('keeps the code out of every URL', async () => {
    apiFetch.mockResolvedValueOnce(found).mockResolvedValueOnce({ success: true })
    renderPanel()
    typeCode('987654')
    await lookUp()
    fireEvent.click(screen.getByRole('button', { name: 'Authorize for living-room' }))
    await screen.findByRole('status')
    for (const [path] of apiFetch.mock.calls) {
      expect(path).not.toContain('987654')
      expect(path).not.toContain('?')
    }
  })

  it('shows the server\'s reason for an unknown code and offers nothing to authorize', async () => {
    apiFetch.mockRejectedValueOnce(Object.assign(new Error('No pending request has that code.'), { status: 404 }))
    renderPanel()
    typeCode('000000')
    fireEvent.click(screen.getByRole('button', { name: 'Look up' }))
    expect((await screen.findByRole('alert')).textContent).toContain('No pending request has that code.')
    expect(screen.queryByRole('button', { name: /Authorize for/ })).toBeNull()
  })

  it('withdraws the request when approval finds it gone', async () => {
    apiFetch.mockResolvedValueOnce(found).mockRejectedValueOnce(Object.assign(new Error('That request has expired.'), { status: 404 }))
    renderPanel()
    typeCode('123456')
    await lookUp()
    fireEvent.click(screen.getByRole('button', { name: 'Authorize for living-room' }))
    expect((await screen.findByRole('alert')).textContent).toContain('expired')
    expect(screen.queryByRole('button', { name: /Authorize for/ })).toBeNull()
  })

  it('withdraws a looked-up request when the code is edited or cancelled', async () => {
    apiFetch.mockResolvedValue(found)
    renderPanel()
    typeCode('123456')
    await lookUp()
    typeCode('123457')
    expect(screen.queryByRole('button', { name: /Authorize for/ })).toBeNull()

    typeCode('123456')
    await lookUp()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByRole('button', { name: /Authorize for/ })).toBeNull()
    expect(screen.getByLabelText('Code').value).toBe('')
  })

  it('renders what the device reports as plain text', async () => {
    apiFetch.mockResolvedValueOnce({
      request_id: 'req-1',
      reported: { client: '<img src=x onerror=alert(1)>', device: '', device_id: '', version: '' },
    })
    const { container } = renderPanel()
    typeCode('123456')
    await lookUp()
    expect(container.querySelector('img')).toBeNull()
    await waitFor(() => expect(screen.getByText(/<img src=x onerror=alert\(1\)>/)).toBeTruthy())
    expect(screen.getByText(/an unnamed device/)).toBeTruthy()
  })
})
