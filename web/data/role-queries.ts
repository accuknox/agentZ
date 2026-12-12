import "server-only"
import { and, asc, inArray, eq, isNull, isNotNull, or } from "drizzle-orm"
import { schema, type getDB } from "@/db"

const { members, roleScopes, memberRoleAssignments, permissionGrants, workspaces } = schema
type Assignment =
  | typeof schema.invitationRoles
  | typeof memberRoleAssignments
  | typeof schema.teamRoles
  | typeof schema.memberRoles

export const assignmentMember = and(
  eq(members.id, memberRoleAssignments.memberId),
  eq(members.organizationId, memberRoleAssignments.organizationId)
)
export const roleWorkspace = and(
  eq(workspaces.id, roleScopes.workspaceId),
  eq(workspaces.organizationId, roleScopes.organizationId)
)
export function roleJoin(assignment: Assignment) {
  return and(
    eq(roleScopes.roleId, assignment.roleId),
    eq(roleScopes.organizationId, assignment.organizationId)
  )
}
export const assignmentRole = roleJoin(memberRoleAssignments)
export function grantJoin(assignment: Assignment) {
  return and(
    eq(permissionGrants.roleId, assignment.roleId),
    eq(permissionGrants.organizationId, assignment.organizationId)
  )
}
export function roleOptions(db: Pick<ReturnType<typeof getDB>, "select">, organizationId: string) {
  return db
    .select({ id: roleScopes.roleId, name: roleScopes.displayName, workspace: workspaces.name })
    .from(roleScopes)
    .leftJoin(workspaces, roleWorkspace)
    .where(
      and(
        eq(roleScopes.organizationId, organizationId),
        or(isNull(roleScopes.workspaceId), isNull(workspaces.deletedAt))
      )
    )
    .orderBy(
      asc(isNotNull(workspaces.name)),
      asc(workspaces.name),
      asc(roleScopes.displayName),
      asc(roleScopes.roleId)
    )
}
export function roleOption({
  id,
  name,
  workspace,
}: {
  id: string
  name: string
  workspace: string | null
}) {
  return {
    id,
    name,
    workspace,
    scope: workspace === null ? "Organisation" : `Workspace · ${workspace}`,
  }
}
export function exactPattern(value: string) {
  return value.replace(/[\\%_]/g, "\\$&")
}

type RoleDatabase = Pick<ReturnType<typeof getDB>, "select">
export async function selectAssignableRoles(
  db: RoleDatabase,
  organizationId: string,
  roleIds: string[]
) {
  if (!roleIds.length) return []
  return db
    .select({ id: roleScopes.roleId, systemRole: roleScopes.systemRole })
    .from(roleScopes)
    .leftJoin(workspaces, roleWorkspace)
    .where(
      and(
        eq(roleScopes.organizationId, organizationId),
        inArray(roleScopes.roleId, roleIds),
        or(isNull(roleScopes.workspaceId), isNull(workspaces.deletedAt))
      )
    )
}
export async function validAssignments(
  db: RoleDatabase,
  organizationId: string,
  roleIds: string[],
  teamIds: string[]
) {
  const roles = await selectAssignableRoles(db, organizationId, roleIds)
  if (roles.length !== roleIds.length) return false
  if (!teamIds.length) return true
  const { teams } = schema
  const selected = await db
    .select({ id: teams.id })
    .from(teams)
    .where(and(eq(teams.organizationId, organizationId), inArray(teams.id, teamIds)))
  return selected.length === teamIds.length
}
