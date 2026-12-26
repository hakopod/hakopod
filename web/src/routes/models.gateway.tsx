import { createFileRoute } from '@tanstack/react-router'
import { ModelGatewaySettings } from '../components/model-gateway'

export const Route = createFileRoute('/models/gateway')({ component: ModelGatewaySettings })
