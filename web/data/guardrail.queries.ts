import "server-only"

import {
  listGuardrailConnections,
  listGuardrailPolicies,
  getGuardrailSettings,
  listGuardrailEventSources,
} from "@/lib/gateway/client"
import type { GatewayScope } from "@/lib/gateway/call"
import { serverCall } from "./gateway"

export function listGuardrailEventSourcesQuery(workspaceId?: string) {
  return listGuardrailEventSources(serverCall(workspaceId))
}

export function listGuardrailConnectionsQuery({
  workspaceId,
  organizationId,
  installationId,
}: GatewayScope) {
  return listGuardrailConnections({
    ...serverCall(workspaceId, organizationId, installationId),
    query: { allow_summary: true },
  })
}

export function listGuardrailPoliciesQuery({
  workspaceId,
  organizationId,
  installationId,
}: GatewayScope) {
  return listGuardrailPolicies({
    ...serverCall(workspaceId, organizationId, installationId),
    query: { allow_summary: true },
  })
}

export function getGuardrailSettingsQuery(workspaceId?: string) {
  return getGuardrailSettings(serverCall(workspaceId))
}
