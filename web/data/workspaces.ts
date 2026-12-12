import "server-only"

import { listGuardrailConnectionsQuery, listGuardrailPoliciesQuery } from "@/data/guardrail.queries"

import { randomUUID } from "node:crypto"
import type { Route } from "next"
import { cache } from "react"
import { and, eq, isNull } from "drizzle-orm"
import {
  createWorkspace,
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
  type McpConnectionSummary,
  type Workspace,
} from "@/lib/gateway/client"
import { getGatewayServerClient } from "@/lib/gateway/server-client"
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
  const client = getGatewayServerClient()
  const workspaces: Workspace[] = []
  let pageToken: string | undefined
  let canCreate = false
  let canEnterOrganization = false
  do {
    const result = await listWorkspaces({
      client,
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
  const result = await listWorkspaces({
    client: getGatewayServerClient(),
    query: { limit: 50, page_token: pageToken },
  })
  if (result.error) return { scope, error: result.error }
  return { directory: result.data, scope }
}

/** resolveWorkspace resolves one Workspace slug without listing the directory. */
export const resolveWorkspace = cache(async (orgSlug: string, workspaceSlug: string) => {
  const scope = await resolveOrganizationSlug(orgSlug)
  if (scope.kind !== "ready") {
    return { scope }
  }

  await activateOrganization(scope.organization.id)
  const workspace = await resolveWorkspaceSlug({
    client: getGatewayServerClient(),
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
    retired: workspace.data.slug !== workspaceSlug,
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
  if (!directoryResult.directory || !("kind" in result)) return { scope: directoryResult.scope }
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

export async function getWorkspaceCreation(orgSlug: string) {
  const scope = await resolveOrganizationSlug(orgSlug)
  if (scope.kind !== "ready" || !scope.organization.superadmin) {
    return { scope }
  }

  await activateOrganization(scope.organization.id)
  const client = getGatewayServerClient()
  const [members, skills, sandboxes, mcps, providers, guardrailConnections, guardrailPolicies] =
    await Promise.all([
      listWorkspaceMemberCandidates({ client }),
      listImmutableSkillsCachedQuery(),
      (async () => {
        const names: string[] = []
        let pageToken: string | undefined
        do {
          const result = await listSandboxes({
            client,
            query: { limit: 200, page_token: pageToken },
          })
          if (result.error) return result
          names.push(...result.data.sandboxes.map(({ name }) => name))
          pageToken = result.data.next_page_token || undefined
        } while (pageToken)
        return { data: names, error: undefined }
      })(),
      (async () => {
        const connections: McpConnectionSummary[] = []
        let pageToken: string | undefined
        do {
          const result = await listMcpConnections({
            client,
            query: { limit: 200, page_token: pageToken },
          })
          if (result.error) return result
          connections.push(...result.data.mcp_connections)
          pageToken = result.data.next_page_token || undefined
        } while (pageToken)
        return { data: connections, error: undefined }
      })(),
      listInferenceProvidersCachedQuery(),
      listGuardrailConnectionsQuery(),
      listGuardrailPoliciesQuery(),
    ])
  if (guardrailConnections.error) return { scope, error: guardrailConnections.error }
  if (guardrailPolicies.error) return { scope, error: guardrailPolicies.error }
  if (members.error) return { scope, error: members.error }
  if (skills.error) return { scope, error: skills.error }
  if (sandboxes.error) return { scope, error: sandboxes.error }
  if (mcps.error) return { scope, error: mcps.error }
  if (providers.error) return { scope, error: providers.error }

  return {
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

export async function getWorkspaceInheritedResources(
  orgSlug: string,
  workspaceSlug: string,
  resourceType: InheritedResourceType,
  sortBy: InheritedResourceSortByQuery,
  sortOrder: InheritedResourceSortOrderQuery
) {
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (
    scope.scope.kind !== "ready" ||
    !scope.scope.organization.superadmin ||
    scope.kind !== "ready"
  ) {
    return
  }
  const result = await listWorkspaceInheritedResources({
    client: getGatewayServerClient(),
    path: { resourceType, workspaceId: scope.workspace.id },
    query: { sort_by: sortBy, sort_order: sortOrder },
  })
  if (result.error) {
    return { error: result.error }
  }
  return { ...scope, resources: result.data.resources }
}

export async function replaceWorkspaceInheritedResourceSelection(
  orgSlug: string,
  workspaceSlug: string,
  resourceType: InheritedResourceType,
  names: string[]
) {
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (
    scope.scope.kind !== "ready" ||
    !scope.scope.organization.superadmin ||
    scope.kind !== "ready"
  ) {
    return
  }
  return replaceWorkspaceInheritedResources({
    body: { names },
    client: getGatewayServerClient(),
    path: { resourceType, workspaceId: scope.workspace.id },
  })
}

export async function provisionWorkspace(orgSlug: string, request: CreateWorkspaceRequest) {
  const scope = await resolveOrganizationSlug(orgSlug)
  if (scope.kind !== "ready" || !scope.organization.superadmin) {
    return
  }

  await activateOrganization(scope.organization.id)
  return createWorkspace({
    body: request,
    client: getGatewayServerClient(),
  })
}

export async function retryWorkspaceProvisioning(orgSlug: string, workspaceId: string) {
  const scope = await resolveOrganizationSlug(orgSlug)
  if (scope.kind !== "ready" || !scope.organization.superadmin) {
    return
  }

  await activateOrganization(scope.organization.id)
  return retryWorkspace({
    client: getGatewayServerClient(),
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
