import { useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { Link, useNavigate } from '@tanstack/react-router'
import { ChevronDown } from 'lucide-react'
import { Menu, MenuItem } from '@hakopod/hatch-ui/components/dropdown-menu'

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

/**
 * Every link stays in the page at its natural width, so the measurement never depends on
 * its own result and cannot loop. Links that do not fit are hidden and listed under "More".
 */
export function MainNavigation({ pages }: { pages: Page[] }) {
  const nav = useRef<HTMLElement>(null)
  const navigate = useNavigate()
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
    // Narrowing the window must not drop focus from a link that just moved into the menu.
    const focused = document.activeElement
    if (focused?.matches('a[data-overflow]') && nav.current?.contains(focused))
      nav.current.querySelector('button')?.focus()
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
      <Menu
        trigger={
          <button
            type="button"
            className="hako-nav-link interactive"
            data-active={Boolean(current) || undefined}
            data-overflow={!hidden.length || undefined}
          >
            More
            {current && <span className="sr-only">, current page: {current.label}</span>}
            {hidden.map((page) => page.badge && <span key={page.to}>{page.badge}</span>)}
            <ChevronDown size={14} aria-hidden="true" />
          </button>
        }
      >
        {hidden.map(({ to, search, label, active, badge }) => (
          <MenuItem key={to} onSelect={() => void navigate({ to, search })}>
            <span className={active ? 'hako-nav-current' : undefined}>{label}</span>
            {active && <span className="sr-only">(current page)</span>}
            {badge}
          </MenuItem>
        ))}
      </Menu>
    </nav>
  )
}
