import { Suspense, type ReactNode } from "react"
import {
  AdministrationLoadingState,
  AdministrationPageHeader,
  AdministrationState,
  type AdministrationPageScope,
} from "@/components/administration"
import { ClusterFeatures, type Feature } from "@/components/cluster-features"
import { RequestError } from "@/components/request-error"
import { ensureActiveTenant, resolveOrganizationSlug } from "@/data/organizations"
import { resolveResourceTarget, type ResourceCluster } from "@/data/resource-target"
import { missingRoute } from "@/data/route-memory"
import { resolveWorkspace } from "@/data/workspaces"
import { type ResourceCapabilities } from "@/lib/gateway/client"

const tenantCapabilities = {
  inference_pools: "inference_pool_capabilities",
  inference_providers: "inference_provider_capabilities",
  mcp_connections: "mcp_connection_capabilities",
  sandboxes: "sandbox_capabilities",
  skills: "skill_capabilities",
} as const

const resourceFeatures: Record<keyof typeof tenantCapabilities, Feature> = {
  inference_pools: "Inference",
  inference_providers: "Inference",
  mcp_connections: "MCPConnections",
  sandboxes: "Sandboxes",
  skills: "Skills",
}

type ResourceScope = {
  /** The Organization or Workspace route that owns the resource. */
  basePath: string
  capabilities: ResourceCapabilities
  /** The organization's own cluster that holds the resource. Unset for Hosted. */
  cluster?: ResourceCluster
  /** Clusters an organization page can switch to. Empty where it cannot. */
  clusters: ResourceCluster[]
  /** The cluster that serves organization calls. Workspace calls are routed by workspace. */
  installationId?: string
  organizationId: string
  pageScope: AdministrationPageScope
  workspaceId?: string
}

export type ScopeParams = Promise<{ orgSlug: string; workspaceSlug?: string; name?: string }>

/** ScopedResourcePage serves one resource page for both Organization and Workspace routes. */
export function ScopedResourcePage(props: {
  params: ScopeParams
  resource: keyof typeof tenantCapabilities
  require?: "read" | "create"
  title: string
  /** Set once every operation on the page works on a customer cluster. */
  searchParams?: Promise<Record<string, string | string[] | undefined>>
  /** The page's own loading layout, when it knows more than its title. */
  fallback?: ReactNode
  children: (scope: ResourceScope) => ReactNode
}) {
  return (
    <Suspense fallback={props.fallback ?? <AdministrationLoadingState scope title={props.title} />}>
      <ScopedResource {...props} />
    </Suspense>
  )
}

async function ScopedResource({
  params,
  resource,
  require = "read",
  title,
  searchParams,
  children,
}: Parameters<typeof ScopedResourcePage>[0]) {
  const forbidden = (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader title={title} />
      <AdministrationState kind="forbidden" />
    </div>
  )
  const { orgSlug, workspaceSlug } = await params
  if (workspaceSlug) {
    const scope = await resolveWorkspace(orgSlug, workspaceSlug)
    if (scope.kind === "error")
      return <RequestError title="Could not load this workspace" error={scope.error} />
    if (scope.kind !== "ready" || !scope.workspace.capabilities[resource][require]) return forbidden
    const { organization } = scope.scope
    return children({
      basePath: `/orgs/${organization.slug}/workspaces/${scope.workspace.slug}`,
      capabilities: scope.workspace.capabilities[resource],
      clusters: [],
      cluster: scope.workspace.installation_id
        ? { id: scope.workspace.installation_id, name: scope.workspace.placement }
        : undefined,
      organizationId: organization.id,
      pageScope: {
        kind: "workspace",
        organizationName: organization.name,
        workspaceName: scope.workspace.name,
      },
      workspaceId: scope.workspace.id,
    })
  }
  const scope = await resolveOrganizationSlug(orgSlug)
  if (scope.kind !== "ready") return forbidden
  const tenant = await ensureActiveTenant(scope.organization.id)
  if (!tenant) return forbidden
  if (tenant.error)
    return <RequestError title="Could not load this organization" error={tenant.error} />
  const capabilities = tenant.data[tenantCapabilities[resource]]
  if (!capabilities[require]) return forbidden
  const target = searchParams
    ? await resolveResourceTarget(scope.organization, (await searchParams).cluster)
    : { clusters: [], unavailable: [] }
  if (!target) return missingRoute()
  const { unavailable, ...selected } = target
  if (selected.cluster?.readOnly && require === "create") return forbidden
  return (
    <ClusterFeatures
      feature={resourceFeatures[resource]}
      placement={selected.cluster?.name}
      unavailable={unavailable}
    >
      {children({
        basePath: `/orgs/${scope.organization.slug}`,
        capabilities: selected.cluster?.readOnly
          ? { ...capabilities, create: false, modify: false, delete: false }
          : capabilities,
        ...selected,
        installationId: selected.cluster?.id,
        organizationId: scope.organization.id,
        pageScope: { kind: "organization", organizationName: scope.organization.name },
      })}
    </ClusterFeatures>
  )
}
