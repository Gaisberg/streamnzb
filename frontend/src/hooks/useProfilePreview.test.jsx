// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, renderHook } from '@testing-library/react'

vi.mock('@/api', () => ({ apiFetch: vi.fn() }))
const { apiFetch } = await import('@/api')
const { useProfilePreview } = await import('./useProfilePreview')

describe('useProfilePreview', () => {
  afterEach(() => vi.useRealTimers())

  it('stops loading and ignores the in-flight answer when the names are cleared', async () => {
    vi.useFakeTimers()
    let answer
    apiFetch.mockImplementation(() => new Promise((resolve) => { answer = resolve }))
    const profile = { name: 'p' }
    const { result, rerender } = renderHook(({ titles }) => useProfilePreview(profile, { titles }), {
      initialProps: { titles: ['Some.Release.2160p'] },
    })
    expect(result.current.loading).toBe(true)

    // The debounce fires and the request goes out; then the box is cleared.
    await act(async () => { vi.advanceTimersByTime(500) })
    rerender({ titles: [] })
    expect(result.current.loading).toBe(false)

    // The stale answer arrives and must not bring results back.
    await act(async () => { answer({ results: [{ title: 'x' }], aggregates: [] }) })
    expect(result.current.results).toBeNull()
  })
})
