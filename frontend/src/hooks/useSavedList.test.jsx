// @vitest-environment jsdom
import { describe, expect, it } from 'vitest'
import { act, renderHook } from '@testing-library/react'
import { useSavedList } from './useSavedList'

describe('useSavedList', () => {
  it('keeps a local edit until the saved list really changes', () => {
    const { result, rerender } = renderHook(({ saved }) => useSavedList(saved), { initialProps: { saved: ['a', 'b'] } })
    act(() => result.current[1](['b', 'a']))
    expect(result.current[0]).toEqual(['b', 'a'])

    // A refetch returning the same content must not undo the pending edit.
    rerender({ saved: ['a', 'b'] })
    expect(result.current[0]).toEqual(['b', 'a'])

    // The saved list changing is adopted.
    rerender({ saved: ['b', 'a', 'c'] })
    expect(result.current[0]).toEqual(['b', 'a', 'c'])
  })
})
