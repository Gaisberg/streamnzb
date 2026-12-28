// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { StreamEndpoints } from '@/components/StreamManagement'
import { TooltipProvider } from '@/components/ui/tooltip'

function renderEndpoints(props) {
  const onCopy = vi.fn()
  render(
    <TooltipProvider>
      <StreamEndpoints stream={{ username: 'tv' }} manifestUrl="http://nas/t/manifest.json" jellyfinUrl="http://nas/jellyfin" onCopy={onCopy} {...props} />
    </TooltipProvider>,
  )
  return onCopy
}

describe('StreamEndpoints', () => {
  afterEach(cleanup)

  it('offers the Nuvio import only when the profile has collections', () => {
    renderEndpoints({ nuvioCollectionsUrl: null })
    expect(screen.queryByText('Collections')).toBeNull()
    cleanup()
    const url = 'http://nas/t/nuvio-collections.json'
    const onCopy = renderEndpoints({ nuvioCollectionsUrl: url })
    fireEvent.click(screen.getByRole('button', { name: 'Copy Nuvio collections URL' }))
    expect(onCopy).toHaveBeenCalledWith('nuvio-collections-tv', url)
  })
})
