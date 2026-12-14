import { Suspense, type ReactNode } from "react"
import {
  AdministrationLoadingState,
  AdministrationPageHeader,
  AdministrationState,
  type AdministrationPageScope,
} from "@/components/administration"
import { RequestError } from "@/components/request-error"
import { ensureActiveTenant, resolveOrganizationSlug } from "@/data/organizations"
import { resolveWorkspace } from "@/data/workspaces"
import { type ResourceCapabilities } from "@/lib/gateway/client"

const tenantCapabilities = {
  inference_pools: "inference_pool_capabilities",
  inference_providers: "inference_provider_capabilities",
  mcp_connections: "mcp_connection_capabilities",
  sandboxes: "sandbox_capabilities",
  skills: "skill_capabilities",
} as const

type ResourceScope = {
  /** The Organization or Workspace route that owns the resource. */
  basePath: string
  capabilities: ResourceCapabilities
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
  return children({
    basePath: `/orgs/${scope.organization.slug}`,
    capabilities,
    organizationId: scope.organization.id,
    pageScope: { kind: "organization", organizationName: scope.organization.name },
  })
}
