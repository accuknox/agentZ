import { browserCall } from "@/lib/gateway/call"
import {
  listCopilotStudioIntegrations,
  getCopilotStudioIntegration,
  listGuardrailPolicies,
  getGuardrailSettings,
} from "@/lib/gateway/client"
import { queryOptions } from "@tanstack/react-query"
async function loadCopilotStudio(workspaceId: string, signal: AbortSignal, integrationId?: string) {
  const call = browserCall(workspaceId, signal)
  const [platform, integration, policies, settings] = await Promise.all([
    listCopilotStudioIntegrations({ ...call, query: { limit: 1 } }),
    integrationId ? getCopilotStudioIntegration({ ...call, path: { integrationId } }) : undefined,
    listGuardrailPolicies({ ...call }),
    getGuardrailSettings({ ...call }),
  ])
  if (platform.error) throw new Error(platform.error.message)
  if (integration?.error) throw new Error(integration.error.message)
  if (policies.error) throw new Error(policies.error.message)
  if (settings.error) throw new Error(settings.error.message)
  return {
    enabled: platform.data.enabled,
    audience: platform.data.audience,
    baseURL: platform.data.base_url,
    integration: integration?.data,
    policies: policies.data.items,
    settings: settings.data,
  }
}

export type CopilotStudioData = Awaited<ReturnType<typeof loadCopilotStudio>>

export function copilotStudioOptions(
  orgSlug: string,
  workspaceSlug: string,
  workspaceId: string,
  integrationId?: string
) {
  return queryOptions({
    queryKey: ["copilotStudio", orgSlug, workspaceSlug, workspaceId, integrationId],
    meta: { externalAgentScope: `${orgSlug}/${workspaceSlug}` },
    queryFn: ({ signal }) => loadCopilotStudio(workspaceId, signal, integrationId),
    retry: false,
  })
}
