import { useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import * as Dropdown from '@radix-ui/react-dropdown-menu'
import { Link } from '@tanstack/react-router'
import { ChevronDown } from 'lucide-react'
import { Brackets } from '@hakopod/hatch-ui/components/brackets'

type Page = {
  to: string
  search?: Record<string, string | undefined>
  label: string
  active: boolean
  badge?: ReactNode
}

/** How many links fit, in order. Room for "More" is only needed when some do not. */
export function fittingLinks(links: number[], more: number, gap: number, room: number) {
  const all = links.reduce((sum, width) => sum + width + gap, -gap)
  if (all <= room) return links.length
  let used = more
  let count = 0
  while (used + gap + links[count] <= room) used += gap + links[count++]
  return count
}

const focusLastLink = (nav: HTMLElement | null) =>
  nav?.querySelector<HTMLElement>('a:last-of-type')?.focus()

/**
 * Every link stays in the page at its natural width, so the measurement never depends on
 * its own result and cannot loop. Links that do not fit are hidden and listed under "More".
 */
export function MainNavigation({ pages }: { pages: Page[] }) {
  const nav = useRef<HTMLElement>(null)
  const [open, setOpen] = useState(false)
  const [fitting, setFitting] = useState(Infinity)
  const names = pages.map((page) => page.label).join()
  useLayoutEffect(() => {
    const element = nav.current
    if (!element) return
    const measure = () => {
      const style = getComputedStyle(element)
      const room =
        element.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight)
      if (!(room > 0)) return // Hidden on small screens.
      const widths = [...element.children].map((item) => item.getBoundingClientRect().width)
      setFitting(
        fittingLinks(widths.slice(0, -1), widths.at(-1)!, parseFloat(style.columnGap), room),
      )
    }
    const sizes = new ResizeObserver(measure)
    sizes.observe(element)
    for (const item of element.children) sizes.observe(item)
    measure()
    return () => sizes.disconnect()
  }, [names])
  const hidden = pages.slice(fitting)
  useLayoutEffect(() => {
    // Resizing the window must not drop focus from a link that just moved into the menu,
    // or from a "More" button that is no longer needed.
    if (!hidden.length) setOpen(false)
    const focused = document.activeElement
    if (!nav.current?.contains(focused)) return
    if (focused?.matches('a[data-overflow]')) nav.current.querySelector('button')?.focus()
    if (focused?.matches('button[data-overflow]')) focusLastLink(nav.current)
  }, [hidden.length])
  const current = hidden.find((page) => page.active)
  return (
    <nav className="hako-global-nav" aria-label="Main navigation" ref={nav}>
      {pages.map(({ to, search, label, active, badge }, index) => (
        <Link
          key={to}
          to={to}
          search={search}
          className="hako-nav-link interactive"
          aria-label={label}
          title={label}
          data-active={active || undefined}
          data-overflow={index >= fitting || undefined}
          aria-current={active ? 'page' : undefined}
        >
          <span>{label}</span>
          {badge}
        </Link>
      ))}
      <Dropdown.Root open={open && hidden.length > 0} onOpenChange={setOpen}>
        <Dropdown.Trigger asChild>
          <button
            type="button"
            className="hako-nav-link interactive"
            data-active={Boolean(current) || undefined}
            data-overflow={!hidden.length || undefined}
          >
            More
            {current && <span className="sr-only">, current page: {current.label}</span>}
            {hidden.map(
              (page) =>
                page.badge && (
                  <span key={page.to} className="empty:hidden">
                    {page.badge}
                  </span>
                ),
            )}
            <ChevronDown size={14} aria-hidden="true" />
          </button>
        </Dropdown.Trigger>
        <Dropdown.Portal>
          <Dropdown.Content
            align="end"
            sideOffset={10}
            collisionPadding={14}
            className="dropdown-content"
            onCloseAutoFocus={(event) => {
              if (hidden.length) return
              event.preventDefault()
              focusLastLink(nav.current)
            }}
          >
            {/* Real links, so a page can also be opened in a new tab. */}
            {hidden.map(({ to, search, label, active, badge }) => (
              <Dropdown.Item key={to} asChild className="menu-item interactive">
                <Link
                  to={to}
                  search={search}
                  aria-current={active ? 'page' : undefined}
                  // The router cancels the click, which would keep the menu open.
                  onClick={() => setOpen(false)}
                >
                  <span className={active ? 'hako-nav-current' : undefined}>{label}</span>
                  {badge}
                  <Brackets />
                </Link>
              </Dropdown.Item>
            ))}
          </Dropdown.Content>
        </Dropdown.Portal>
      </Dropdown.Root>
    </nav>
  )
}
