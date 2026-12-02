import { message } from '../lib/api'
import { dashboardEdition } from '../lib/dashboard-edition'
import { engineName } from '../lib/database-view'
import { databaseControllerInstallCommand, databaseControllersDocs } from '../lib/databases'
import { Copy } from './shared'

// Explains a missing database controller with its install command on self-hosted dashboards.
export function DatabaseControllerError({ error, engine }: { error: unknown; engine: string }) {
  const command = databaseControllerInstallCommand(error, engine, dashboardEdition.cloud)
  if (!command) return <>{message(error)}</>
  return (
    <span className="grid gap-2">
      <strong>The {engineName(engine)} controller is not installed or not ready</strong>
      <span>An installation owner runs this once on the Hakopod server to install it:</span>
      <span className="flex items-start gap-2">
        <code className="flex-1 select-all break-all rounded bg-muted px-2 py-1 font-mono text-xs text-foreground">
          {command}
        </code>
        <Copy value={command} label="Copy install command" iconOnly />
      </span>
      <a href={databaseControllersDocs} target="_blank" rel="noreferrer" className="underline">
        Install the database controllers
      </a>
      <span className="text-xs text-muted-foreground">{message(error)}</span>
    </span>
  )
}
