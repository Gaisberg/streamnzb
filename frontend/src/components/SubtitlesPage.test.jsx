// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { SubtitlesPage } from '@/components/SubtitlesPage'

const A = { name: 'Alpha', url: 'https://a.example.com/apikey=KEY-A/manifest.json' }
const B = { name: 'Beta', url: 'https://b.example.com/apikey=KEY-B/manifest.json' }
const A2 = { name: 'Alpha', url: 'https://a.example.com/apikey=KEY-A-ROTATED/manifest.json' }

function renderPage(providers, sendCommand = vi.fn().mockResolvedValue({ message: 'Saved.' })) {
  const toast = { show: vi.fn(), clear: vi.fn() }
  const view = (list) => <SubtitlesPage config={{ subtitle_providers: list }} sendCommand={sendCommand} toast={toast} />
  const { rerender } = render(view(providers))
  return { sendCommand, toast, update: (list) => rerender(view(list)) }
}

const lastPatch = (sendCommand) => sendCommand.mock.calls.at(-1)[1]
const urlInput = (index) => screen.getAllByLabelText('Provider manifest URL')[index]
const nameInput = (index) => screen.getAllByLabelText('Provider name')[index]
const typeInto = (input, value) => { fireEvent.change(input, { target: { value } }); fireEvent.blur(input) }
const deferred = () => { let resolve; let reject; const promise = new Promise((res, rej) => { resolve = res; reject = rej }); return { promise, resolve, reject } }

// memoryBackend keeps the provider list as the server does and applies the
// precondition when a call is processed: the first `hold` calls wait in held until
// the test runs them, so another administrator's change can land first.
function memoryBackend(initial, hold = 0) {
  const backend = { store: initial, held: [], calls: 0 }
  const apply = (payload) => {
    if (JSON.stringify(payload.subtitle_providers_expect) !== JSON.stringify(backend.store)) {
      throw Object.assign(new Error('Validation failed'), { fieldErrors: { subtitle_providers: 'The providers changed since this page loaded.' } })
    }
    backend.store = payload.subtitle_providers
    return {}
  }
  backend.sendCommand = vi.fn((command, payload) => new Promise((resolve, reject) => {
    const run = () => { try { resolve(apply(payload)) } catch (error) { reject(error) } }
    if (backend.calls++ < hold) backend.held.push(run)
    else run()
  }))
  return backend
}

describe('SubtitlesPage', () => {
  afterEach(cleanup)

  it('says nothing is offered when no provider is configured', () => {
    renderPage([])
    expect(screen.getByText(/No providers configured/)).toBeTruthy()
  })

  it('masks every stored manifest URL', () => {
    renderPage([A, B])
    const urls = screen.getAllByLabelText('Provider manifest URL')
    expect(urls).toHaveLength(2)
    urls.forEach((input) => expect(input.getAttribute('type')).toBe('password'))
    expect(document.body.textContent).not.toContain('KEY-A')
  })

  it('replaces one provider, sends the others unchanged and says what it was built from', async () => {
    const { sendCommand } = renderPage([A, B])
    const next = { name: 'Beta', url: 'https://b.example.com/apikey=KEY-B2/manifest.json' }
    typeInto(urlInput(1), next.url)
    await waitFor(() => expect(sendCommand).toHaveBeenCalled())
    const [command, payload] = sendCommand.mock.calls[0]
    expect(command).toBe('save_config')
    expect(Object.keys(payload).sort()).toEqual(['subtitle_providers', 'subtitle_providers_expect'])
    expect(payload.subtitle_providers).toEqual([A, next])
    expect(payload.subtitle_providers_expect).toEqual([A, B])
  })

  it('does not write when a field is focused and left without an edit', () => {
    const { sendCommand } = renderPage([A, B])
    for (const input of [urlInput(0), nameInput(0), urlInput(1)]) {
      fireEvent.focus(input)
      fireEvent.blur(input)
    }
    expect(sendCommand).not.toHaveBeenCalled()
  })

  it('shows a row the config refreshed, and leaving it untouched writes nothing', () => {
    const { sendCommand, update } = renderPage([A, B])
    update([A2, B]) // another admin rotated Alpha's key
    expect(urlInput(0).value).toBe(A2.url)
    fireEvent.focus(urlInput(0))
    fireEvent.blur(urlInput(0))
    fireEvent.blur(urlInput(1))
    expect(sendCommand).not.toHaveBeenCalled()
  })

  it('does not write for an unrelated config update', () => {
    const sendCommand = vi.fn().mockResolvedValue({})
    const toast = { show: vi.fn() }
    const { rerender } = render(<SubtitlesPage config={{ subtitle_providers: [A, B], log_level: 'INFO' }} sendCommand={sendCommand} toast={toast} />)
    rerender(<SubtitlesPage config={{ subtitle_providers: [A, B], log_level: 'DEBUG' }} sendCommand={sendCommand} toast={toast} />)
    expect(sendCommand).not.toHaveBeenCalled()
    expect(urlInput(0).value).toBe(A.url)
  })

  it('edits Beta on top of an Alpha another admin has rotated, so the old key is not written back', async () => {
    const { sendCommand, update } = renderPage([A, B])
    update([A2, B])
    const next = { name: 'Beta', url: 'https://b.example.com/apikey=KEY-B2/manifest.json' }
    typeInto(urlInput(1), next.url)
    await waitFor(() => expect(sendCommand).toHaveBeenCalled())
    const payload = lastPatch(sendCommand)
    expect(payload.subtitle_providers).toEqual([A2, next])
    expect(payload.subtitle_providers_expect).toEqual([A2, B])
    expect(JSON.stringify(payload)).not.toContain('apikey=KEY-A/')
  })

  it('renames a provider on top of the URL the config holds now', async () => {
    const { sendCommand, update } = renderPage([A, B])
    update([A2, B])
    typeInto(nameInput(0), 'Alpha renamed')
    await waitFor(() => expect(sendCommand).toHaveBeenCalled())
    expect(lastPatch(sendCommand).subtitle_providers).toEqual([{ name: 'Alpha renamed', url: A2.url }, B])
  })

  it('runs overlapping saves one after the other, each built on the previous result', async () => {
    const first = deferred()
    const sendCommand = vi.fn()
      .mockImplementationOnce(() => first.promise)
      .mockResolvedValue({ message: 'Saved.' })
    renderPage([A, B], sendCommand)
    const alpha = { name: 'Alpha', url: 'https://a.example.com/apikey=KEY-A2/manifest.json' }
    const beta = { name: 'Beta', url: 'https://b.example.com/apikey=KEY-B2/manifest.json' }
    typeInto(urlInput(0), alpha.url)
    typeInto(urlInput(1), beta.url) // saved while the first response is still pending
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(1))
    await new Promise((r) => setTimeout(r, 30))
    expect(sendCommand).toHaveBeenCalledTimes(1) // the second waits for the first

    first.resolve({ message: 'Saved.' })
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(2))
    const [, one] = sendCommand.mock.calls[0]
    const [, two] = sendCommand.mock.calls[1]
    expect(one.subtitle_providers).toEqual([alpha, B])
    expect(one.subtitle_providers_expect).toEqual([A, B])
    expect(two.subtitle_providers).toEqual([alpha, beta]) // the second keeps the first's change
    expect(two.subtitle_providers_expect).toEqual([alpha, B])
  })

  it('keeps the next save usable after a refused one, and keeps what was typed', async () => {
    const refusal = Object.assign(new Error('Validation failed'), { fieldErrors: { subtitle_providers: 'The providers changed since this page loaded.' } })
    const sendCommand = vi.fn().mockRejectedValueOnce(refusal).mockResolvedValue({})
    const { toast } = renderPage([A, B], sendCommand)
    typeInto(urlInput(1), 'https://b.example.com/apikey=KEY-B2/manifest.json')
    await waitFor(() => expect(toast.show).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' })))
    expect(urlInput(1).value).toBe('https://b.example.com/apikey=KEY-B2/manifest.json')
    fireEvent.blur(urlInput(1)) // the retry
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(2))
    expect(lastPatch(sendCommand).subtitle_providers_expect).toEqual([A, B])
  })

  it('adds a provider after the existing ones once both fields are filled', async () => {
    const { sendCommand } = renderPage([A])
    fireEvent.click(screen.getByRole('button', { name: /Add provider/ }))
    typeInto(nameInput(1), ' Gamma ')
    expect(sendCommand).not.toHaveBeenCalled() // URL still empty
    typeInto(urlInput(1), 'https://c.example.com/manifest.json')
    await waitFor(() => expect(sendCommand).toHaveBeenCalled())
    expect(lastPatch(sendCommand).subtitle_providers).toEqual([A, { name: 'Gamma', url: 'https://c.example.com/manifest.json' }])
    expect(lastPatch(sendCommand).subtitle_providers_expect).toEqual([A])
  })

  it('stops offering Add at the provider limit', () => {
    const five = ['1', '2', '3', '4', '5'].map((n) => ({ name: `P${n}`, url: `https://p${n}.example.com/manifest.json` }))
    renderPage(five)
    expect(screen.getByRole('button', { name: /Add provider/ }).disabled).toBe(true)
  })

  it('removes one provider by identity after confirmation and keeps the rest', async () => {
    const { sendCommand, update } = renderPage([A, B])
    fireEvent.click(screen.getByRole('button', { name: 'Remove Alpha' }))
    expect(sendCommand).not.toHaveBeenCalled()
    update([B, A2]) // the list was reordered and Alpha rotated while the dialog was open
    fireEvent.click(await screen.findByRole('button', { name: 'Remove' }))
    await waitFor(() => expect(sendCommand).toHaveBeenCalled())
    expect(lastPatch(sendCommand).subtitle_providers).toEqual([B])
    expect(lastPatch(sendCommand).subtitle_providers_expect).toEqual([B, A2])
  })

  it('says so, and writes nothing, when the provider to remove is already gone', async () => {
    const { sendCommand, toast, update } = renderPage([A, B])
    fireEvent.click(screen.getByRole('button', { name: 'Remove Alpha' }))
    update([B])
    fireEvent.click(await screen.findByRole('button', { name: 'Remove' }))
    await waitFor(() => expect(toast.show).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' })))
    expect(sendCommand).not.toHaveBeenCalled()
  })

  it('numbers an unnamed provider in a refusal and never shows its URL', async () => {
    const stored = { name: '', url: 'https://a.example.com/apikey=KEY-HAND/manifest.json' }
    const refusal = Object.assign(new Error('Validation failed'), {
      fieldErrors: { 'subtitle_providers.0.name': 'Name is required' },
    })
    const { toast } = renderPage([stored, B], vi.fn().mockRejectedValue(refusal))
    typeInto(urlInput(1), 'https://b.example.com/apikey=KEY-B2/manifest.json')
    await waitFor(() => expect(toast.show).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' })))
    const { message } = toast.show.mock.calls.find(([status]) => status.type === 'error')[0]
    expect(message).toContain('Subtitle provider 1: Name is required')
    expect(message).not.toContain('KEY-')
    expect(message).not.toContain('example.com')
  })

  it('sends a rename and then a URL edit to the same row, whatever the row is called by then', async () => {
    const first = deferred()
    const sendCommand = vi.fn().mockImplementationOnce(() => first.promise).mockResolvedValue({})
    renderPage([A, B], sendCommand)
    typeInto(nameInput(0), 'Alpha renamed')
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(1))
    const url = 'https://a.example.com/apikey=KEY-A2/manifest.json'
    typeInto(urlInput(0), url) // typed while the rename is still being saved
    first.resolve({})
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(2))
    const second = sendCommand.mock.calls[1][1]
    expect(second.subtitle_providers).toEqual([{ name: 'Alpha renamed', url }, B])
    expect(second.subtitle_providers_expect).toEqual([{ name: 'Alpha renamed', url: A.url }, B])
    await waitFor(() => expect(urlInput(0).value).toBe(url))
    expect(screen.getAllByLabelText('Provider name')[0].value).toBe('Alpha renamed')
  })

  it('saves a value typed back while the change it undoes is still pending', async () => {
    const first = deferred()
    const sendCommand = vi.fn().mockImplementationOnce(() => first.promise).mockResolvedValue({})
    renderPage([A, B], sendCommand)
    const changed = 'https://a.example.com/apikey=KEY-A2/manifest.json'
    typeInto(urlInput(0), changed)
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(1))
    typeInto(urlInput(0), A.url) // the saved value again, before the first answer
    await new Promise((r) => setTimeout(r, 30))
    expect(sendCommand).toHaveBeenCalledTimes(1) // queued behind the first, not dropped, not overlapping
    first.resolve({})
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(2))
    const [, second] = sendCommand.mock.calls[1]
    expect(second.subtitle_providers).toEqual([A, B])
    expect(second.subtitle_providers_expect).toEqual([{ name: 'Alpha', url: changed }, B])
    await new Promise((r) => setTimeout(r, 30))
    expect(urlInput(0).value).toBe(A.url)
    typeInto(urlInput(0), A.url)
    expect(sendCommand).toHaveBeenCalledTimes(2) // and nothing more once they agree
  })

  describe('a save refused as stale', () => {
    const later = 'https://a.example.com/apikey=KEY-A-LATER/manifest.json'
    const settle = () => new Promise((r) => setTimeout(r, 50))

    it('voids the saves queued behind it, so a credential another administrator rotated is not rolled back', async () => {
      const backend = memoryBackend([A, B], 1)
      const { update } = renderPage([A, B], backend.sendCommand)
      typeInto(urlInput(0), later) // saved: held at the server
      await waitFor(() => expect(backend.sendCommand).toHaveBeenCalledTimes(1))
      typeInto(urlInput(0), A.url) // the reversal, queued behind it
      backend.store = [A2, B] // another administrator rotates the credential...
      update([A2, B]) // ...and the page's configuration refreshes before the first save is answered
      backend.held[0]() // the server now sees the first save: stale
      await settle()
      expect(backend.store).toEqual([A2, B]) // the rotated credential survives
      expect(backend.sendCommand).toHaveBeenCalledTimes(1) // the reversal was never sent
      expect(urlInput(0).value).toBe(A.url) // and what was typed is still there
    })

    it('voids every save queued from the stale list, whichever row it is for', async () => {
      const backend = memoryBackend([A, B], 1)
      const { update } = renderPage([A, B], backend.sendCommand)
      typeInto(urlInput(0), later)
      await waitFor(() => expect(backend.sendCommand).toHaveBeenCalledTimes(1))
      typeInto(urlInput(1), 'https://b.example.com/apikey=KEY-B2/manifest.json') // another row
      typeInto(nameInput(0), 'Alpha renamed') // and another field
      typeInto(urlInput(0), A.url)
      backend.store = [A2, B]
      update([A2, B])
      backend.held[0]()
      await settle()
      expect(backend.sendCommand).toHaveBeenCalledTimes(1)
      expect(backend.store).toEqual([A2, B])
      expect(urlInput(1).value).toBe('https://b.example.com/apikey=KEY-B2/manifest.json')
      expect(nameInput(0).value).toBe('Alpha renamed')
      expect(urlInput(0).value).toBe(A.url)
    })

    it('lets the next deliberate edit through, built on the refreshed list', async () => {
      const backend = memoryBackend([A, B], 1)
      const { update } = renderPage([A, B], backend.sendCommand)
      typeInto(urlInput(0), later)
      await waitFor(() => expect(backend.sendCommand).toHaveBeenCalledTimes(1))
      typeInto(urlInput(0), A.url)
      backend.store = [A2, B]
      update([A2, B])
      backend.held[0]()
      await settle()
      fireEvent.blur(urlInput(0)) // the administrator decides to go ahead
      await waitFor(() => expect(backend.sendCommand).toHaveBeenCalledTimes(2))
      expect(backend.sendCommand.mock.calls[1][1].subtitle_providers_expect).toEqual([A2, B])
      await waitFor(() => expect(backend.store).toEqual([A, B]))
      typeInto(urlInput(1), 'https://b.example.com/apikey=KEY-B2/manifest.json') // and saving works as before
      await waitFor(() => expect(backend.sendCommand).toHaveBeenCalledTimes(3))
    })

    it('still runs a queued reversal when the first save succeeds', async () => {
      const backend = memoryBackend([A, B], 1)
      renderPage([A, B], backend.sendCommand)
      typeInto(urlInput(0), later)
      await waitFor(() => expect(backend.sendCommand).toHaveBeenCalledTimes(1))
      typeInto(urlInput(0), A.url)
      backend.held[0]()
      await waitFor(() => expect(backend.sendCommand).toHaveBeenCalledTimes(2))
      await waitFor(() => expect(backend.store).toEqual([A, B]))
      await settle()
      expect(urlInput(0).value).toBe(A.url)
    })
  })

  it('keeps the reversal when the change it undoes fails', async () => {
    const refusal = Object.assign(new Error('Validation failed'), { fieldErrors: { 'subtitle_providers.0.url': 'Must be an https:// manifest URL' } })
    const first = deferred()
    const sendCommand = vi.fn().mockImplementationOnce(() => first.promise).mockResolvedValue({})
    const { toast } = renderPage([A, B], sendCommand)
    typeInto(urlInput(0), 'http://a.example.com/apikey=KEY-A2/manifest.json')
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(1))
    typeInto(urlInput(0), A.url)
    first.reject(refusal)
    await waitFor(() => expect(toast.show).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' })))
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(2)) // the queued reversal still runs, and states the saved value
    expect(lastPatch(sendCommand).subtitle_providers).toEqual([A, B])
    expect(urlInput(0).value).toBe(A.url)
  })

  it('locks a new provider while it is being added, and builds its row from what was sent', async () => {
    const first = deferred()
    const sendCommand = vi.fn().mockImplementationOnce(() => first.promise)
    renderPage([A], sendCommand)
    fireEvent.click(screen.getByRole('button', { name: /Add provider/ }))
    typeInto(nameInput(1), 'Gamma')
    typeInto(urlInput(1), 'https://c.example.com/manifest.json')
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(1))
    await waitFor(() => expect(nameInput(1).disabled).toBe(true))
    expect(urlInput(1).disabled).toBe(true) // newer input cannot be typed into a row about to be replaced
    expect(screen.getByRole('button', { name: 'Discard new provider' }).disabled).toBe(true) // nor can it be discarded
    expect(nameInput(0).disabled).toBe(false) // other rows are untouched
    expect(urlInput(0).disabled).toBe(false)
    first.resolve({})
    await waitFor(() => expect(screen.getAllByLabelText('Provider name')).toHaveLength(2))
    await waitFor(() => expect(nameInput(1).disabled).toBe(false))
    expect(nameInput(1).value).toBe('Gamma')
    expect(urlInput(1).value).toBe('https://c.example.com/manifest.json')
    expect(sendCommand).toHaveBeenCalledTimes(1)
  })

  it('keeps a new provider\'s draft and unlocks it when adding it fails', async () => {
    const refusal = Object.assign(new Error('Validation failed'), { fieldErrors: { 'subtitle_providers.1.url': 'Must be an https:// manifest URL' } })
    const first = deferred()
    const sendCommand = vi.fn().mockImplementationOnce(() => first.promise).mockResolvedValue({})
    const { toast } = renderPage([A], sendCommand)
    fireEvent.click(screen.getByRole('button', { name: /Add provider/ }))
    typeInto(nameInput(1), 'Gamma')
    typeInto(urlInput(1), 'http://c.example.com/manifest.json')
    await waitFor(() => expect(screen.getByRole('button', { name: 'Discard new provider' }).disabled).toBe(true))
    first.reject(refusal)
    await waitFor(() => expect(toast.show).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' })))
    await waitFor(() => expect(nameInput(1).disabled).toBe(false))
    expect(urlInput(1).disabled).toBe(false)
    expect(screen.getByRole('button', { name: 'Discard new provider' }).disabled).toBe(false)
    expect(nameInput(1).value).toBe('Gamma')
    expect(urlInput(1).value).toBe('http://c.example.com/manifest.json')
    typeInto(urlInput(1), 'https://c.example.com/manifest.json') // corrected, and saved
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(2))
    expect(lastPatch(sendCommand).subtitle_providers).toEqual([A, { name: 'Gamma', url: 'https://c.example.com/manifest.json' }])
  })

  it('keeps what was typed while a save ran', async () => {
    const first = deferred()
    renderPage([A], vi.fn().mockImplementationOnce(() => first.promise))
    typeInto(urlInput(0), 'https://a.example.com/apikey=KEY-1/manifest.json')
    fireEvent.change(urlInput(0), { target: { value: 'https://a.example.com/apikey=KEY-2/manifest.json' } })
    first.resolve({})
    await new Promise((r) => setTimeout(r, 30))
    expect(urlInput(0).value).toBe('https://a.example.com/apikey=KEY-2/manifest.json')
  })

  it('does not repeat a save that is still running when the field is blurred again', async () => {
    const first = deferred()
    const { sendCommand } = renderPage([A], vi.fn().mockImplementationOnce(() => first.promise).mockResolvedValue({}))
    typeInto(urlInput(0), 'https://a.example.com/apikey=KEY-1/manifest.json')
    fireEvent.blur(urlInput(0))
    fireEvent.blur(urlInput(0))
    first.resolve({})
    await new Promise((r) => setTimeout(r, 30))
    expect(sendCommand).toHaveBeenCalledTimes(1)
  })

  it('sends the stored list as it is held, so a hand-edited value does not conflict, and adopts what was saved', async () => {
    const stored = { name: ' Alpha ', url: ' https://a.example.com/manifest.json' }
    const { sendCommand } = renderPage([stored, B])
    typeInto(urlInput(1), 'https://b.example.com/apikey=KEY-B2/manifest.json')
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(1))
    const one = lastPatch(sendCommand)
    expect(one.subtitle_providers_expect).toEqual([stored, B])
    expect(one.subtitle_providers[0]).toEqual({ name: 'Alpha', url: 'https://a.example.com/manifest.json' })
    // The next save builds on what the server now holds: the trimmed list.
    typeInto(urlInput(1), 'https://b.example.com/apikey=KEY-B3/manifest.json')
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(2))
    expect(lastPatch(sendCommand).subtitle_providers_expect).toEqual(one.subtitle_providers)
  })

  it('ignores an old config that arrives while a save is running', async () => {
    const first = deferred()
    const { sendCommand, update } = renderPage([A, B], vi.fn().mockImplementationOnce(() => first.promise).mockResolvedValue({}))
    const next = { name: 'Beta', url: 'https://b.example.com/apikey=KEY-B2/manifest.json' }
    typeInto(urlInput(1), next.url)
    update([A, B, { name: 'Other', url: 'https://o.example.com/manifest.json' }]) // arrives mid-save
    first.resolve({})
    await waitFor(() => expect(urlInput(1).value).toBe(next.url))
    typeInto(urlInput(0), 'https://a.example.com/apikey=KEY-A2/manifest.json')
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(2))
    expect(lastPatch(sendCommand).subtitle_providers_expect).toEqual([A, next])
  })

  it('refused as stale: keeps the draft, takes the latest config, and the retry goes through', async () => {
    const refusal = Object.assign(new Error('Validation failed'), { fieldErrors: { subtitle_providers: 'The providers changed since this page loaded.' } })
    const sendCommand = vi.fn().mockRejectedValueOnce(refusal).mockResolvedValue({})
    const { update } = renderPage([A, B], sendCommand)
    const draft = 'https://b.example.com/apikey=KEY-B2/manifest.json'
    update([A2, B]) // the refresh the page gets
    typeInto(urlInput(1), draft)
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(1))
    expect(lastPatch(sendCommand).subtitle_providers_expect).toEqual([A2, B])
    await new Promise((r) => setTimeout(r, 30))
    expect(urlInput(1).value).toBe(draft)
    fireEvent.blur(urlInput(1))
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(2))
    expect(lastPatch(sendCommand).subtitle_providers).toEqual([A2, { name: 'Beta', url: draft }])
  })

  it('takes the latest config when a save is refused as stale after the config changed mid-save', async () => {
    const first = deferred()
    const { sendCommand, update, toast } = renderPage([A, B], vi.fn().mockImplementationOnce(() => first.promise).mockResolvedValue({}))
    typeInto(urlInput(1), 'https://b.example.com/apikey=KEY-B2/manifest.json')
    update([A2, B]) // another admin rotates Alpha while our save runs; ignored for now
    first.reject(Object.assign(new Error('x'), { fieldErrors: { subtitle_providers: 'The providers changed since this page loaded.' } }))
    await waitFor(() => expect(toast.show).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' })))
    await waitFor(() => expect(urlInput(0).value).toBe(A2.url))
    fireEvent.blur(urlInput(1))
    await waitFor(() => expect(sendCommand).toHaveBeenCalledTimes(2))
    expect(lastPatch(sendCommand).subtitle_providers_expect).toEqual([A2, B])
  })

  it('removes the right provider after the list was reordered', async () => {
    const { sendCommand, update } = renderPage([A, B])
    update([B, A])
    fireEvent.click(screen.getByRole('button', { name: 'Remove Alpha' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Remove' }))
    await waitFor(() => expect(sendCommand).toHaveBeenCalled())
    expect(lastPatch(sendCommand).subtitle_providers).toEqual([B])
    expect(lastPatch(sendCommand).subtitle_providers_expect).toEqual([B, A])
  })

  it('names the refused provider without repeating its URL', async () => {
    const refusal = Object.assign(new Error('Validation failed'), {
      fieldErrors: { 'subtitle_providers.0.url': 'Must be an https:// manifest URL' },
    })
    const { toast } = renderPage([A], vi.fn().mockRejectedValue(refusal))
    typeInto(urlInput(0), 'http://a.example.com/apikey=KEY-A/manifest.json')
    await waitFor(() => expect(toast.show).toHaveBeenCalledWith(expect.objectContaining({ type: 'error' })))
    const { message } = toast.show.mock.calls.find(([status]) => status.type === 'error')[0]
    expect(message).toContain('Alpha: Must be an https:// manifest URL')
    expect(message).not.toContain('KEY-A')
    expect(message).not.toContain('example.com')
  })
})
