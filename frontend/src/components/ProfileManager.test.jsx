// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { ProfileManager } from '@/components/ProfileManager'

const profiles = [{ name: 'Used' }, { name: 'Spare' }]
const usage = { used: ['Kids'] }

function renderManager(props = {}) {
  const onSave = vi.fn()
  render(
    <ProfileManager
      profiles={profiles}
      onSave={onSave}
      usage={usage}
      newProfile={(name) => ({ name })}
      describeDelete={(profile) => `Delete ${profile.name}?`}
      renderEditor={() => null}
      {...props}
    />,
  )
  return onSave
}

const openDelete = () => fireEvent.click(screen.getByRole('button', { name: /^Delete$/ }))

describe('ProfileManager delete', () => {
  afterEach(cleanup)

  it('confirms and deletes when nothing blocks it', () => {
    const onSave = renderManager()
    openDelete()
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText('Delete Used?')).toBeTruthy()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }))
    expect(onSave).toHaveBeenCalledWith([{ name: 'Spare' }])
  })

  it('shows the blocking reason and offers no Delete', () => {
    const deleteBlockedReason = vi.fn((profile, used) => (used[profile.name.toLowerCase()] ? 'In use by Kids.' : ''))
    const onSave = renderManager({ deleteBlockedReason })
    openDelete()
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText('In use by Kids.')).toBeTruthy()
    expect(within(dialog).queryByText('Delete Used?')).toBeNull()
    expect(within(dialog).queryByRole('button', { name: 'Delete' })).toBeNull()
    expect(deleteBlockedReason).toHaveBeenCalledWith(profiles[0], usage)
    // The first Close is the footer button; the corner X is labelled Close too.
    fireEvent.click(within(dialog).getAllByRole('button', { name: 'Close' })[0])
    expect(onSave).not.toHaveBeenCalled()
  })
})
