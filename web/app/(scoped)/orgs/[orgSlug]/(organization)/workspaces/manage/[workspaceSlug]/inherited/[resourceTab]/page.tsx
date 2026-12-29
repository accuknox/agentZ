import { RememberRoute, missingRoute } from "@/data/route-memory"
import { Suspense, type ComponentProps, type ReactNode } from "react"
import { InheritedResourceForm } from "@/features/workspaces/inherited-resource-form"
import { ProviderIcon } from "@/features/inference/providers/provider-shared"
import { renderMcpServerIcon } from "@/features/mcps/catalog"
import { AdministrationState } from "@/components/administration"
import { listGuardrailConnectionsQuery, listGuardrailPoliciesQuery } from "@/data/guardrail.queries"
import { listInferenceProvidersCachedQuery } from "@/data/inference-provider.queries"
import { listMcpConnectionsCachedQuery } from "@/data/mcp.queries"
import { resolveWorkspace, getWorkspaceInheritedResources } from "@/data/workspaces"
import type { InheritedResourceType } from "@/lib/gateway/client"
import * as z from "zod"
import { searchParamStringSchema } from "@/lib/search-params"
import { RequestError } from "@/components/request-error"

export const metadata = { title: "Inherited resources" }

const searchSchema = z.object({
  sort_by: searchParamStringSchema.pipe(z.enum(["name", "status"]).default("name")),
  sort_order: searchParamStringSchema.pipe(z.enum(["asc", "desc"]).default("asc")),
})

type Props = PageProps<"/orgs/[orgSlug]/workspaces/manage/[workspaceSlug]/inherited/[resourceTab]">

export default function InheritedResourcePage(props: Props) {
  return (
    <Suspense
      fallback={
        <div inert>
          <InheritedResourceForm
            icons={{}}
            label="resources"
            orgSlug=""
            workspaceSlug=""
            resourceType="skill"
            sortBy="name"
            sortOrder="asc"
          />
        </div>
      }
    >
      <InheritedResourceContent {...props} />
    </Suspense>
  )
}

async function InheritedResourceContent({ params, searchParams }: Props) {
  const [{ orgSlug, resourceTab, workspaceSlug }, search] = await Promise.all([
    params,
    searchParams,
  ])
  const parsed = searchSchema.safeParse(search)
  if (!parsed.success)
    return (
      <RequestError
        resetFilters
        title="Invalid resource sorting"
        description="Choose a supported sort field and order."
      />
    )
  const sorting = parsed.data
  const resources: Record<string, { label: string; type: InheritedResourceType }> = {
    "guardrail-providers": { label: "Guardrail providers", type: "guardrail_connection" },
    "guardrail-policies": { label: "Optional guardrail policies", type: "guardrail_policy" },
    skills: { label: "Skills", type: "skill" },
    sandboxes: { label: "Sandboxes", type: "sandbox" },
    "mcp-connections": { label: "MCP Connections", type: "mcp_connection" },
    "inference-providers": { label: "Inference Providers", type: "inference_provider" },
  }
  const resource = resources[resourceTab]
  if (!resource) return missingRoute()
  const form = {
    label: resource.label,
    orgSlug,
    resourceType: resource.type,
    sortBy: sorting.sort_by,
    sortOrder: sorting.sort_order,
    workspaceSlug,
  }

  return (
    <Suspense fallback={<InheritedResourceForm {...form} icons={{}} />}>
      <InheritedResources {...form} />
    </Suspense>
  )
}

async function InheritedResources(
  form: Omit<ComponentProps<typeof InheritedResourceForm>, "displayNames" | "icons" | "resources">
) {
  const { label, orgSlug, resourceType, sortBy, sortOrder, workspaceSlug } = form
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind === "error")
    return <RequestError title="Could not load this workspace" error={scope.error} />
  if (scope.scope.kind !== "ready" || !scope.scope.organization.superadmin)
    return <AdministrationState kind="forbidden" />
  if (scope.kind !== "ready") return missingRoute()
  const [result, enrichment] = await Promise.all([
    getWorkspaceInheritedResources(orgSlug, workspaceSlug, resourceType, sortBy, sortOrder),
    // Hosted names would mislabel a cluster's own resources, which carry theirs.
    scope.workspace.installation_id
      ? { icons: {}, displayNames: undefined }
      : resourceDetails(resourceType, label, scope.scope.organization.id),
  ])
  if (!result) return <AdministrationState kind="forbidden" />
  if (result.error)
    return <RequestError title={`Could not load ${label.toLowerCase()}`} error={result.error} />

  if ("error" in enrichment) return enrichment.error
  const { icons, displayNames } = enrichment
  return (
    <>
      <RememberRoute />
      <InheritedResourceForm
        {...form}
        displayNames={displayNames}
        icons={icons}
        resources={result.resources}
        unavailable={result.unavailable}
        workspace={{ organizationId: scope.scope.organization.id, id: scope.workspace.id }}
      />
    </>
  )
}

async function resourceDetails(
  resourceType: InheritedResourceType,
  label: string,
  organizationId: string
) {
  let displayNames: Record<string, string> | undefined
  const icons: Record<string, ReactNode> = {}
  if (resourceType === "guardrail_policy" || resourceType === "guardrail_connection") {
    const result =
      resourceType === "guardrail_policy"
        ? await listGuardrailPoliciesQuery({ organizationId })
        : await listGuardrailConnectionsQuery({ organizationId })
    if (result.error)
      return {
        error: (
          <RequestError title={`Could not load ${label.toLowerCase()}`} error={result.error} />
        ),
      }
    displayNames = Object.fromEntries(
      result.data.items.map((item) => [item.name, item.displayName])
    )
  }
  if (resourceType === "inference_provider") {
    const providers = await listInferenceProvidersCachedQuery(undefined, organizationId)
    if (providers.error)
      return {
        error: <RequestError title="Could not load model providers" error={providers.error} />,
      }
    displayNames = {}
    for (const provider of providers.providers) {
      displayNames[provider.id] = provider.display_name
      icons[provider.id] = (
        <ProviderIcon
          className="size-4 shrink-0"
          provider={provider.catalog_provider}
          kind={provider.kind}
        />
      )
    }
  }
  if (resourceType === "mcp_connection") {
    let pageToken: string | undefined
    do {
      const page = await listMcpConnectionsCachedQuery(
        { limit: 200, page_token: pageToken },
        undefined,
        organizationId
      )
      if (page.error)
        return { error: <RequestError title="Could not load MCP connections" error={page.error} /> }
      for (const connection of page.mcpConnections) {
        if (connection.endpoint_url) {
          icons[connection.name] = renderMcpServerIcon(connection.endpoint_url, {
            "aria-hidden": true,
            className: "size-4 shrink-0",
          })
        }
      }
      pageToken = page.nextPageToken || undefined
    } while (pageToken)
  }

  return { icons, displayNames }
}
