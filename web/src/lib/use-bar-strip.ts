import { useState, type FocusEvent, type KeyboardEvent, type PointerEvent } from 'react'

/**
 * A list of thin bars that is one tab stop. Arrow keys move between bars, and pointing
 * anywhere on the list picks the nearest one. The chosen bar is described in text by the caller.
 */
export function useBarStrip(count: number) {
  const [picked, setChosen] = useState<number | null>(null)
  const last = count - 1
  const chosen = picked === null ? null : Math.min(last, picked)
  // A bar is only a few pixels wide on a phone, so the whole strip decides which day is meant.
  const point = (event: PointerEvent<HTMLUListElement>) => {
    const { left, width } = event.currentTarget.getBoundingClientRect()
    const index = Math.floor(((event.clientX - left) / width) * count)
    setChosen(Math.min(last, Math.max(0, index)))
  }
  return {
    chosen,
    list: {
      onKeyDown: (event: KeyboardEvent<HTMLUListElement>) => {
        const from = chosen ?? last
        const to = {
          ArrowLeft: from - 1,
          ArrowRight: from + 1,
          ArrowUp: from - 7,
          ArrowDown: from + 7,
          Home: 0,
          End: last,
        }[event.key]
        if (to === undefined) return
        event.preventDefault()
        const next = Math.min(last, Math.max(0, to))
        setChosen(next)
        event.currentTarget.querySelectorAll('button')[next]?.focus()
      },
      onPointerDown: point,
      onPointerMove: point,
      onPointerUp: (event: PointerEvent<HTMLUListElement>) => {
        // A drag does not focus anything by itself, and only focus can leave again.
        if (event.pointerType !== 'mouse' && chosen !== null)
          event.currentTarget.querySelectorAll('button')[chosen].focus({ preventScroll: true })
      },
      // The finger turned out to scroll the page.
      onPointerCancel: () => setChosen(null),
      onPointerLeave: (event: PointerEvent<HTMLUListElement>) => {
        // Lifting a finger keeps the day; a mouse that leaves gives way to the focused day.
        if (event.pointerType !== 'mouse') return
        const bars = [...event.currentTarget.querySelectorAll('button')]
        const focused = bars.indexOf(document.activeElement as HTMLButtonElement)
        setChosen(focused < 0 ? null : focused)
      },
      onBlur: (event: FocusEvent<HTMLUListElement>) => {
        if (!event.currentTarget.contains(event.relatedTarget)) setChosen(null)
      },
    },
    bar: (index: number) => ({
      type: 'button' as const,
      tabIndex: index === (chosen ?? last) ? 0 : -1,
      onFocus: () => setChosen(index),
      onClick: () => setChosen(index),
    }),
  }
}
