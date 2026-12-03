import { useCallback, useEffect, useRef, useState } from 'react'

const VISIBLE_MS = 2600
const FADE_MS = 180

// useStatusToast drives the one status toast the settings pages share: a
// success or progress message fades after a moment, an error stays until the
// next message or an explicit clear — a refusal nobody had time to read is a
// refusal nobody can act on.
export function useStatusToast() {
  const [status, setStatus] = useState(null)
  const [visible, setVisible] = useState(false)
  const timers = useRef([])

  const clearTimers = () => {
    timers.current.forEach((handle) => window.clearTimeout(handle))
    timers.current = []
  }

  const show = useCallback((next) => {
    clearTimers()
    if (!next?.message) {
      setVisible(false)
      setStatus(null)
      return
    }
    setStatus(next)
    window.requestAnimationFrame(() => setVisible(true))
    if (next.type === 'error') return
    timers.current.push(window.setTimeout(() => {
      setVisible(false)
      timers.current.push(window.setTimeout(() => setStatus(null), FADE_MS))
    }, VISIBLE_MS))
  }, [])

  const clear = useCallback(() => show(null), [show])

  useEffect(() => clearTimers, [])

  return { status, visible, show, clear }
}
