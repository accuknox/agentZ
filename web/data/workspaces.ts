import "server-only"

import { listGuardrailConnectionsQuery, listGuardrailPoliciesQuery } from "@/data/guardrail.queries"

import { randomUUID } from "node:crypto"
import type { Route } from "next"
import { cache } from "react"
import { and, eq, isNull } from "drizzle-orm"
import {
  createWorkspace,
  listClusterInheritedResources,
  listMcpConnections,
  listSandboxes,
  listWorkspaceInheritedResources,
  type InheritedResourceSortByQuery,
  type InheritedResourceSortOrderQuery,
  listWorkspaceMemberCandidates,
  listWorkspaces,
  replaceWorkspaceInheritedResources,
  resolveWorkspaceSlug,
  retryWorkspace,
  type CreateWorkspaceRequest,
  type InheritedResourceType,
  type Workspace,
} from "@/lib/gateway/client"
import { listWorkspaceRemovals } from "@/data/retirement"
import { canRegisterCluster, listClusters } from "@/data/clusters"
import { workspacePlacements } from "@/lib/resource-target"
import { serverCall } from "@/data/gateway"
import { allPages } from "@/lib/gateway/call"
import {
  activateOrganization,
  getOrganizationSession,
  isActiveSuperadmin,
  resolveOrganizationSlug,
} from "@/data/organizations"
import { getDB, schema } from "@/db"
import { listInferenceProvidersCachedQuery } from "@/data/inference-provider.queries"
import { listAgentsCachedQuery } from "@/data/agent.queries"
import { listImmutableSkillsCachedQuery } from "@/data/skill.queries"
import { dayjs } from "@/lib/format"

export const getWorkspaceDirectory = cache(async (orgSlug: string) => {
  const scope = await resolveOrganizationSlug(orgSlug)
  if (scope.kind !== "ready") {
    return { scope }
  }

  await activateOrganization(scope.organization.id)
  const call = serverCall()
  const workspaces: Workspace[] = []
  let pageToken: string | undefined
  let canCreate = false
  let canEnterOrganization = false
  do {
    const result = await listWorkspaces({
      ...call,
      query: { limit: 200, page_token: pageToken },
    })
    if (result.error) return { scope, error: result.error }
    workspaces.push(...result.data.workspaces)
    canCreate = result.data.can_create
    canEnterOrganization = result.data.can_enter_organization
    pageToken = result.data.next_page_token || undefined
  } while (pageToken)

  return {
    directory: {
      can_create: canCreate,
      can_enter_organization: canEnterOrganization,
      next_page_token: "",
      workspaces,
    },
    scope,
  }
})

export async function getWorkspacePage(orgSlug: string, pageToken?: string) {
  const scope = await resolveOrganizationSlug(orgSlug)
  if (scope.kind !== "ready") return { scope }

  await activateOrganization(scope.organization.id)
  const [result, removals] = await Promise.all([
    listWorkspaces({
      ...serverCall(),
      query: { limit: 50, page_token: pageToken },
    }),
    scope.organization.superadmin ? listWorkspaceRemovals(scope.organization.id) : [],
  ])
  if (result.error) return { scope, error: result.error }
  return { directory: result.data, removals, scope }
}

/** resolveWorkspace resolves one Workspace slug without listing the directory. */
export const resolveWorkspace = cache(async (orgSlug: string, workspaceSlug: string) => {
  const scope = await resolveOrganizationSlug(orgSlug)
  if (scope.kind !== "ready") {
    return { scope }
  }

  await activateOrganization(scope.organization.id)
  const workspace = await resolveWorkspaceSlug({
    ...serverCall(),
    path: { workspaceSlug },
  })
  if (workspace.response?.status === 404) {
    return { kind: "not-found" as const, scope }
  }
  if (workspace.error) {
    return { kind: "error" as const, scope, error: workspace.error }
  }

  return {
    kind: "ready" as const,
    scope,
    workspace: workspace.data,
  }
})

/** getWorkspaceScope adds the Workspace directory the switcher needs. */
export const getWorkspaceScope = cache(async (orgSlug: string, workspaceSlug: string) => {
  const [directoryResult, result] = await Promise.all([
    getWorkspaceDirectory(orgSlug),
    resolveWorkspace(orgSlug, workspaceSlug),
  ])
  if (directoryResult.error) {
    return { kind: "error" as const, scope: directoryResult.scope, error: directoryResult.error }
  }
  if (!directoryResult.directory || !result.kind) return { scope: directoryResult.scope }
  return { ...result, directory: directoryResult.directory }
})

export async function resolveWorkspaceDestination(
  orgSlug: string,
  workspaceSlug: string
): Promise<Route | undefined> {
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind !== "ready") {
    return
  }

  const root = `/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}`
  if (scope.workspace.type === "coding") return `${root}/projects` as Route
  if (scope.workspace.capabilities.agents.author) {
    return `${root}/agents` as Route
  }

  const agents = await listAgentsCachedQuery(undefined, scope.workspace.id)
  if (!agents.error && agents.agents.length > 0) {
    return `${root}/agents` as Route
  }
  if (scope.workspace.capabilities.observability.read) {
    return `${root}/lens/traces` as Route
  }
  // Settings-only members need a main destination that does not redirect
  // back into settings.
  return root as Route
}

export const getWorkspacePlacements = cache(async (orgSlug: string) => {
  if (!(await canRegisterCluster(orgSlug))) return []
  const page = await listClusters(orgSlug)
  return page?.clusters ? workspacePlacements(page.clusters) : []
})

export async function getWorkspaceCreation(orgSlug: string) {
  const scope = await resolveOrganizationSlug(orgSlug)
  if (scope.kind !== "ready" || !scope.organization.superadmin) {
    return { scope }
  }

  const organizationId = scope.organization.id
  const call = serverCall(undefined, organizationId)
  const [
    members,
    skills,
    sandboxes,
    mcps,
    providers,
    guardrailConnections,
    guardrailPolicies,
    placements,
  ] = await Promise.all([
    listWorkspaceMemberCandidates(call),
    listImmutableSkillsCachedQuery(undefined, organizationId),
    allPages(
      (query) => listSandboxes({ ...call, query }),
      (page) => page.sandboxes.map(({ name }) => name)
    ),
    allPages(
      (query) => listMcpConnections({ ...call, query }),
      (page) => page.mcp_connections
    ),
    listInferenceProvidersCachedQuery(undefined, organizationId),
    listGuardrailConnectionsQuery({ organizationId }),
    listGuardrailPoliciesQuery({ organizationId }),
    getWorkspacePlacements(orgSlug),
  ])
  if (guardrailConnections.error) return { scope, error: guardrailConnections.error }
  if (guardrailPolicies.error) return { scope, error: guardrailPolicies.error }
  if (members.error) return { scope, error: members.error }
  if (skills.error) return { scope, error: skills.error }
  if (sandboxes.error) return { scope, error: sandboxes.error }
  if (mcps.error) return { scope, error: mcps.error }
  if (providers.error) return { scope, error: providers.error }

  return {
    placements,
    candidates: members.data.members,
    resources: {
      guardrail_connections: guardrailConnections.data.items.map(
        ({ name, displayName, provider }) => ({
          name,
          displayName,
          provider,
        })
      ),
      guardrail_policies: guardrailPolicies.data.items
        .filter((item) => !item.mandatory)
        .map(({ name, displayName }) => ({ name, displayName })),
      skills: skills.skills.map(({ name }) => name),
      sandboxes: sandboxes.data,
      mcp_connections: mcps.data.map(({ endpoint_url, name }) => ({ endpoint_url, name })),
      inference_providers: providers.providers.map(
        ({ catalog_provider, display_name, id, kind }) => ({
          catalog_provider,
          display_name,
          id,
          kind,
        })
      ),
    },
    scope,
  }
}

/** What a new workspace on a customer cluster can inherit, by resource type. */
export async function getClusterInheritance(orgSlug: string, clusterId: string) {
  const failed = (error = "This cluster could not be read.") => ({ kind: "error" as const, error })
  const scope = await resolveOrganizationSlug(orgSlug)
  if (scope.kind !== "ready" || !scope.organization.superadmin) return failed()
  const call = serverCall(undefined, scope.organization.id)
  const load = async (resourceType: InheritedResourceType) => {
    const result = await listClusterInheritedResources({
      ...call,
      path: { clusterId, resourceType },
    })
    if (result.error) throw new Error(result.error.message)
    return result.data.resources.map(({ name, display_name }) => ({
      value: name,
      label: display_name ? `${display_name} (${name})` : name,
    }))
  }
  try {
    const [
      guardrail_connections,
      guardrail_policies,
      skills,
      sandboxes,
      mcp_connections,
      inference_providers,
    ] = await Promise.all([
      load("guardrail_connection"),
      load("guardrail_policy"),
      load("skill"),
      load("sandbox"),
      load("mcp_connection"),
      load("inference_provider"),
    ])
    return {
      kind: "ready" as const,
      options: {
        guardrail_connections,
        guardrail_policies,
        skills,
        sandboxes,
        mcp_connections,
        inference_providers,
      },
    }
  } catch (error) {
    return failed(error instanceof Error ? error.message : undefined)
  }
}

export async function getWorkspaceInheritedResources(
  orgSlug: string,
  workspaceSlug: string,
  resourceType: InheritedResourceType,
  sortBy: InheritedResourceSortByQuery,
  sortOrder: InheritedResourceSortOrderQuery
) {
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind !== "ready" || !scope.scope.organization.superadmin) {
    return
  }
  const result = await listWorkspaceInheritedResources({
    ...serverCall(),
    path: { resourceType, workspaceId: scope.workspace.id },
    query: { sort_by: sortBy, sort_order: sortOrder },
  })
  if (result.error) {
    return { error: result.error }
  }
  return { ...scope, resources: result.data.resources, unavailable: result.data.unavailable }
}

export async function replaceWorkspaceInheritedResourceSelection(
  orgSlug: string,
  workspaceSlug: string,
  resourceType: InheritedResourceType,
  names: string[]
) {
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind !== "ready" || !scope.scope.organization.superadmin) {
    return
  }
  return replaceWorkspaceInheritedResources({
    body: { names },
    ...serverCall(),
    path: { resourceType, workspaceId: scope.workspace.id },
  })
}

export async function provisionWorkspace(
  orgSlug: string,
  request: CreateWorkspaceRequest,
  key: string
) {
  const scope = await resolveOrganizationSlug(orgSlug)
  if (scope.kind !== "ready" || !scope.organization.superadmin) {
    return
  }

  await activateOrganization(scope.organization.id)
  return createWorkspace({
    body: request,
    ...serverCall(),
    headers: { "Idempotency-Key": key },
  })
}

export async function retryWorkspaceProvisioning(orgSlug: string, workspaceId: string) {
  const scope = await resolveOrganizationSlug(orgSlug)
  if (scope.kind !== "ready" || !scope.organization.superadmin) {
    return
  }

  await activateOrganization(scope.organization.id)
  return retryWorkspace({
    ...serverCall(),
    path: { workspaceId },
  })
}

export async function updateWorkspaceName(orgSlug: string, workspaceId: string, name: string) {
  const organizationSession = await getOrganizationSession()
  if (!organizationSession) return { error: "forbidden" as const }

  return getDB().transaction(async (tx) => {
    const [workspace] = await tx
      .select({
        id: schema.workspaces.id,
        name: schema.workspaces.name,
        organizationId: schema.workspaces.organizationId,
      })
      .from(schema.workspaces)
      .innerJoin(
        schema.organizations,
        eq(schema.organizations.id, schema.workspaces.organizationId)
      )
      .where(
        and(
          eq(schema.organizations.slug, orgSlug),
          eq(schema.workspaces.id, workspaceId),
          isNull(schema.workspaces.deletedAt)
        )
      )
      .for("update")
      .limit(1)
    if (!workspace) return { error: "not-found" as const }

    const superadmin = await isActiveSuperadmin(
      tx,
      workspace.organizationId,
      organizationSession.session.user.id
    )

    const eventTrail = {
      action: "workspace.modify",
      actorId: organizationSession.session.user.id,
      actorType: "user" as const,
      after: [{ field: "name", value: name }],
      before: [{ field: "name", value: workspace.name }],
      category: "workspace" as const,
      id: `event-trail-${randomUUID()}`,
      organizationId: workspace.organizationId,
      result: superadmin ? ("succeeded" as const) : ("denied" as const),
      targetId: workspace.id,
      targetType: "workspace",
      workspaceId: workspace.id,
    } satisfies typeof schema.eventTrailEvents.$inferInsert

    if (!superadmin) {
      await tx.insert(schema.eventTrailEvents).values(eventTrail)
      return { error: "forbidden" as const }
    }
    if (workspace.name !== name) {
      await tx
        .update(schema.workspaces)
        .set({ name, updatedAt: dayjs().toDate() })
        .where(eq(schema.workspaces.id, workspace.id))
    }
    await tx.insert(schema.eventTrailEvents).values(eventTrail)
    return { organizationId: workspace.organizationId, workspaceId: workspace.id }
  })
}
