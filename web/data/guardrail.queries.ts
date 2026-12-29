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

export function listGuardrailConnectionsQuery(scope: GatewayScope) {
  return listGuardrailConnections({
    ...serverCall(scope.workspaceId, scope.organizationId, scope.installationId),
    query: { allow_summary: true },
  })
}

export function listGuardrailPoliciesQuery(scope: GatewayScope) {
  return listGuardrailPolicies({
    ...serverCall(scope.workspaceId, scope.organizationId, scope.installationId),
    query: { allow_summary: true },
  })
}

export function getGuardrailSettingsQuery(workspaceId?: string) {
  return getGuardrailSettings(serverCall(workspaceId))
}
