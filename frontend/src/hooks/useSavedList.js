import { useState } from 'react'

// useSavedList is a local, editable copy of a list that lives in the saved
// config (providers, indexers). Pages update it optimistically around a save —
// a dragged row moves at once — and it adopts the config's version whenever
// that actually changes: a successful save's refetch, another tab's edit, or
// the rollback after a refused one. Comparing by content rather than identity
// keeps a refetch that returns the same list from clobbering a pending edit.
export function useSavedList(saved) {
  const [list, setList] = useState(saved)
  const [adopted, setAdopted] = useState(() => JSON.stringify(saved))
  const signature = JSON.stringify(saved)
  if (signature !== adopted) {
    setAdopted(signature)
    setList(saved)
  }
  return [list, setList]
}
