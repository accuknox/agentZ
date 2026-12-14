import "server-only"

import {
  listGuardrailConnections,
  listGuardrailPolicies,
  getGuardrailSettings,
  listGuardrailEventSources,
} from "@/lib/gateway/client"
import { serverCall } from "./gateway"

export function listGuardrailEventSourcesQuery(workspaceId?: string) {
  return listGuardrailEventSources(serverCall(workspaceId))
}

export function listGuardrailConnectionsQuery(workspaceId?: string) {
  return listGuardrailConnections(serverCall(workspaceId))
}

export function listGuardrailPoliciesQuery(workspaceId?: string) {
  return listGuardrailPolicies(serverCall(workspaceId))
}

export function getGuardrailSettingsQuery(workspaceId?: string) {
  return getGuardrailSettings(serverCall(workspaceId))
}
