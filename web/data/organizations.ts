import "server-only"
import { assignmentMember, roleJoin, grantJoin } from "./role-queries"

import type { Route } from "next"
import { cache } from "react"
import { and, asc, countDistinct, eq, isNotNull, isNull, or } from "drizzle-orm"
import { getDB, schema } from "@/db"
import { getEnv } from "@/lib/env"
import { headers } from "next/headers"
import { getAuth, getAuthSession } from "@/lib/auth"

export type OrganizationSummary = {
  id: string
  logo: string | null
  name: string
  slug: string
  superadmin: boolean
}

type OrganizationDatabase = Pick<ReturnType<typeof getDB>, "select">

class FinalSuperadminError extends Error {}

export async function preserveActiveSuperadmin<T>(mutation: () => Promise<T>) {
  try {
    return await mutation()
  } catch (error) {
    if (error instanceof FinalSuperadminError) {
      return { error: "final-superadmin" as const }
    }
    throw error
  }
}

export async function assertActiveSuperadmin(db: OrganizationDatabase, organizationId: string) {
  const [row] = await db
    .select({ count: countDistinct(schema.memberRoleAssignments.memberId) })
    .from(schema.memberRoleAssignments)
    .innerJoin(schema.members, assignmentMember)
    .innerJoin(schema.roleScopes, roleJoin(schema.memberRoleAssignments))
    .where(
      and(
        eq(schema.memberRoleAssignments.organizationId, organizationId),
        isNull(schema.members.disabledAt),
        eq(schema.roleScopes.systemRole, "superadmin")
      )
    )
  if (!row?.count) throw new FinalSuperadminError()
}

export async function isActiveSuperadmin(
  db: OrganizationDatabase,
  organizationId: string,
  userId: string
): Promise<boolean> {
  const [role] = await db
    .select({ id: schema.memberRoleAssignments.roleId })
    .from(schema.memberRoleAssignments)
    .innerJoin(schema.members, assignmentMember)
    .innerJoin(schema.roleScopes, roleJoin(schema.memberRoleAssignments))
    .where(
      and(
        eq(schema.members.organizationId, organizationId),
        eq(schema.members.userId, userId),
        isNull(schema.members.disabledAt),
        eq(schema.roleScopes.systemRole, "superadmin"),
        eq(schema.roleScopes.immutable, true),
        isNull(schema.roleScopes.workspaceId)
      )
    )
    .limit(1)
  return role !== undefined
}

export async function lockOrganizationForSuperadmin(
  db: OrganizationDatabase,
  organizationId: string,
  userId: string
): Promise<boolean> {
  await db
    .select({ id: schema.organizations.id })
    .from(schema.organizations)
    .where(eq(schema.organizations.id, organizationId))
    .for("update")
  return isActiveSuperadmin(db, organizationId, userId)
}

async function accessibleOrganizations(userId: string): Promise<OrganizationSummary[]> {
  const db = getDB()
  const organizationRows = db
    .select({
      id: schema.organizations.id,
      logo: schema.organizations.logo,
      name: schema.organizations.name,
      slug: schema.organizations.slug,
    })
    .from(schema.members)
    .innerJoin(schema.organizations, eq(schema.organizations.id, schema.members.organizationId))
    .where(and(eq(schema.members.userId, userId), isNull(schema.members.disabledAt)))
    .orderBy(asc(schema.organizations.createdAt), asc(schema.organizations.id))
  const assignmentRows = db
    .selectDistinct({
      organizationId: schema.members.organizationId,
      systemRole: schema.roleScopes.systemRole,
    })
    .from(schema.memberRoleAssignments)
    .innerJoin(schema.members, assignmentMember)
    .innerJoin(schema.roleScopes, roleJoin(schema.memberRoleAssignments))
    .leftJoin(schema.permissionGrants, grantJoin(schema.memberRoleAssignments))
    .where(
      and(
        eq(schema.members.userId, userId),
        isNull(schema.members.disabledAt),
        or(isNotNull(schema.permissionGrants.resource), isNotNull(schema.roleScopes.systemRole))
      )
    )
  const [rows, assignments] = await Promise.all([organizationRows, assignmentRows])
  const superadminIds = new Set(
    assignments
      .filter(({ systemRole }) => systemRole === "superadmin")
      .map(({ organizationId }) => organizationId)
  )
  const accessibleIds = new Set(assignments.map(({ organizationId }) => organizationId))
  return rows
    .filter((organization) => accessibleIds.has(organization.id))
    .map((organization) => ({
      ...organization,
      superadmin: superadminIds.has(organization.id),
    }))
}

export const getOrganizationSession = cache(async () => {
  const authSession = await getAuthSession()
  if (!authSession) {
    return
  }
  const { requestHeaders, session } = authSession
  return {
    activeOrganizationId: session.session.activeOrganizationId,
    organizations: await accessibleOrganizations(session.user.id),
    requestHeaders,
    session,
  }
})

/**
 * getPrivateOrganizationSession is getOrganizationSession for "use cache: private" scopes.
 * React.cache does not cross those scopes, but Next.js shares this result across all of them
 * within one request and never across production requests. Private scopes cannot write
 * cookies, so this read never refreshes the session; request-scope reads keep refreshing it.
 */
export async function getPrivateOrganizationSession() {
  "use cache: private"
  const session = await getAuth().api.getSession({
    headers: await headers(),
    query: { disableRefresh: true },
  })
  if (!session) {
    return
  }
  return {
    activeOrganizationId: session.session.activeOrganizationId,
    organizations: await accessibleOrganizations(session.user.id),
    session,
  }
}

export const resolveOrganizationSlug = cache(async (slug: string) =>
  resolveSlug(slug, await getOrganizationSession())
)

async function resolveSlug<
  Session extends { organizations: OrganizationSummary[]; session: { user: { id: string } } },
>(slug: string, organizationSession: Session | undefined) {
  if (!organizationSession) {
    return { kind: "unauthorized" as const }
  }

  const db = getDB()
  const [organization] = await db
    .select({
      id: schema.organizations.id,
      logo: schema.organizations.logo,
      name: schema.organizations.name,
      slug: schema.organizations.slug,
    })
    .from(schema.organizations)
    .where(eq(schema.organizations.slug, slug))
    .limit(1)

  if (!organization) {
    return { kind: "not-found" as const }
  }

  const accessible = organizationSession.organizations.find(
    (candidate) => candidate.id === organization.id
  )
  if (!accessible) {
    const [membership] = await db
      .select({ disabledAt: schema.members.disabledAt })
      .from(schema.members)
      .where(
        and(
          eq(schema.members.organizationId, organization.id),
          eq(schema.members.userId, organizationSession.session.user.id)
        )
      )
      .limit(1)
    // Without a membership an organization reads as missing, so a slug never
    // reveals that it exists.
    if (!membership) {
      return { kind: "not-found" as const }
    }
    if (membership.disabledAt) {
      return {
        kind: "disabled" as const,
        organizationSession,
      }
    }
    return {
      kind: "zero-access" as const,
      organization: { ...organization, superadmin: false },
      organizationSession,
    }
  }

  return {
    kind: "ready" as const,
    organization: accessible,
    organizationSession,
  }
}

export async function activateOrganization(organizationId: string) {
  const organizationSession = await getOrganizationSession()
  const organization = organizationSession?.organizations.find(
    (candidate) => candidate.id === organizationId
  )
  if (!organizationSession || !organization) {
    return
  }

  if (organizationSession.activeOrganizationId !== organization.id) {
    await getAuth().api.setActiveOrganization({
      body: { organizationId: organization.id },
      headers: organizationSession.requestHeaders,
    })
    organizationSession.activeOrganizationId = organization.id
  }

  return organization
}

export async function rootOrganizationPath(): Promise<Route> {
  const organizationSession = await getOrganizationSession()
  if (!organizationSession) {
    return "/signin"
  }

  const firstOrganization = organizationSession.organizations[0]
  if (!firstOrganization) {
    return "/settings/account"
  }

  const organization =
    organizationSession.organizations.find(
      (candidate) => candidate.id === organizationSession.activeOrganizationId
    ) ?? firstOrganization
  const [lastContext] = await getDB()
    .select({ route: schema.lastAccessibleContexts.route })
    .from(schema.lastAccessibleContexts)
    .where(
      and(
        eq(schema.lastAccessibleContexts.userId, organizationSession.session.user.id),
        eq(schema.lastAccessibleContexts.organizationId, organization.id)
      )
    )
    .limit(1)

  await activateOrganization(organization.id)
  return organizationDestination(organization, lastContext?.route)
}

export async function resolveOrganizationDestination(
  organizationId: string
): Promise<Route | undefined> {
  const organizationSession = await getOrganizationSession()
  const organization = organizationSession?.organizations.find(
    (candidate) => candidate.id === organizationId
  )
  if (!organizationSession || !organization) {
    return
  }

  const [lastContext] = await getDB()
    .select({ route: schema.lastAccessibleContexts.route })
    .from(schema.lastAccessibleContexts)
    .where(
      and(
        eq(schema.lastAccessibleContexts.userId, organizationSession.session.user.id),
        eq(schema.lastAccessibleContexts.organizationId, organization.id)
      )
    )
    .limit(1)

  return organizationDestination(organization, lastContext?.route)
}

function organizationDestination(organization: OrganizationSummary, savedRoute?: string): Route {
  const root = `/orgs/${organization.slug}`
  if (savedRoute?.startsWith(`${root}/`)) {
    const segments = savedRoute.slice(root.length + 1).split("/")
    const workspaceLanding = segments[0] === "workspaces" && segments.length === 2
    if (!workspaceLanding) {
      return `${savedRoute}?__restore=1` as Route
    }
  }

  if (organization.superadmin) {
    return `${root}/workspaces` as Route
  }

  return root as Route
}

export async function organizationActor(orgSlug: string, requireSuperadmin = true) {
  const scope = await resolveOrganizationSlug(orgSlug)
  if (scope.kind !== "ready" || (requireSuperadmin && !scope.organization.superadmin)) return
  return {
    organization: scope.organization,
    organizationId: scope.organization.id,
    userId: scope.organizationSession.session.user.id,
    requestHeaders: scope.organizationSession.requestHeaders,
  }
}

/** organizationActor for "use cache: private" scopes; see getPrivateOrganizationSession. */
export async function privateOrganizationActor(orgSlug: string, requireSuperadmin = true) {
  const scope = await resolveSlug(orgSlug, await getPrivateOrganizationSession())
  if (scope.kind !== "ready" || (requireSuperadmin && !scope.organization.superadmin)) return
  return {
    organization: scope.organization,
    organizationId: scope.organization.id,
    userId: scope.organizationSession.session.user.id,
  }
}

export async function getJoinOrganization(key: { slug: string } | { id: string }) {
  const db = getDB()
  const {
    organizations,
    socialAdmissionPolicies: policy,
    socialAdmissionGoogleDomains: google,
    socialAdmissionGithubRules: github,
  } = schema
  const [org] = await db
    .select({
      id: organizations.id,
      name: organizations.name,
      logo: organizations.logo,
      slug: organizations.slug,
      enabled: policy.enabled,
      googleEnabled: policy.googleEnabled,
      githubEnabled: policy.githubEnabled,
      googleRules: db.$count(google, eq(google.organizationId, organizations.id)),
      githubRules: db.$count(github, eq(github.organizationId, organizations.id)),
    })
    .from(organizations)
    .leftJoin(policy, eq(policy.organizationId, organizations.id))
    .where("id" in key ? eq(organizations.id, key.id) : eq(organizations.slug, key.slug))
    .limit(1)
  if (!org) return
  const env = getEnv()
  return {
    id: org.id,
    name: org.name,
    logo: org.logo,
    slug: org.slug,
    googleAvailable:
      org.enabled === true &&
      org.googleEnabled === true &&
      org.googleRules > 0 &&
      env.GOOGLE_CLIENT_ID !== undefined,
    githubAvailable:
      org.enabled === true &&
      org.githubEnabled === true &&
      org.githubRules > 0 &&
      env.GITHUB_CLIENT_ID !== undefined,
  }
}
