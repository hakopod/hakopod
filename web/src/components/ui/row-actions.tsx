import { Ellipsis } from 'lucide-react'
import { Menu, MenuItem } from '@hakopod/hatch-ui/components/dropdown-menu'
import { Button } from './button'

export function RowActions({
  id,
  label,
  actions,
}: {
  /** Lets a dialog opened from this menu give focus back to it. */
  id?: string
  label: string
  actions: { label: string; run: () => void; destructive?: boolean; disabled?: boolean }[]
}) {
  return (
    <Menu
      trigger={
        <Button id={id} variant="ghost" size="icon" aria-label={`Actions for ${label}`}>
          <Ellipsis />
        </Button>
      }
    >
      {actions.map((action) => (
        <MenuItem
          key={action.label}
          onSelect={action.run}
          destructive={action.destructive}
          disabled={action.disabled}
        >
          {action.label}
        </MenuItem>
      ))}
    </Menu>
  )
}
