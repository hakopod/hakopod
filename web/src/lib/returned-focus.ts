import { useLayoutEffect, useRef } from 'react'

/**
 * A pressed button is disabled while its request runs, and a disabled element
 * loses the keyboard focus. Gives it back when the request ends, unless the
 * person or the page has put the focus somewhere else by then.
 */
export function useReturnedFocus(busy: boolean) {
  const pressed = useRef<HTMLElement | null>(null)
  useLayoutEffect(() => {
    if (busy) {
      pressed.current =
        document.activeElement instanceof HTMLElement && document.activeElement !== document.body
          ? document.activeElement
          : null
      return
    }
    const element = pressed.current
    pressed.current = null
    if (element?.isConnected && (document.activeElement || document.body) === document.body)
      element.focus()
  }, [busy])
}
