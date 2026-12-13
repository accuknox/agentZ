import { cache, Suspense } from "react"
import Link from "next/link"
import { KeyRound } from "lucide-react"
import { and, arrayContains, asc, desc, eq, inArray, isNotNull, isNull } from "drizzle-orm"
import { alias } from "drizzle-orm/pg-core"
import { AdministrationPageHeader } from "@/components/administration"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { apiKeyGrantType } from "@/lib/validation/delegation"
import { getAuthSession } from "@/lib/auth"
import { getDB, schema } from "@/db"
import { listAPIKeys } from "@/data/delegations"
import { APIKeys } from "@/features/applications/api-keys"
import {
  ConnectedApplications,
  type ConnectedApplication,
} from "@/features/applications/connected-applications"

export const metadata = { title: "Connected applications" }

export default function ConnectedApplicationsPage() {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader
        title="Connected applications"
        actions={
          <Suspense>
            <CreateAPIKey />
          </Suspense>
        }
      />
      <Suspense fallback={<ConnectedApplications applications={[]} loading workspaces={{}} />}>
        <ConnectedApplicationsContent />
      </Suspense>
      <Suspense fallback={null}>
        <ApplicationKeys />
      </Suspense>
    </div>
  )
}

async function CreateAPIKey() {
  const session = await getAuthSession()
  if (!session) return null
  const applications = await getDB()
    .select({ clientId: schema.oauthClients.clientId, name: schema.oauthClients.name })
    .from(schema.oauthClients)
    .innerJoin(
      schema.members,
      and(
        eq(schema.members.organizationId, schema.oauthClients.referenceId),
        eq(schema.members.userId, session.session.user.id),
        isNull(schema.members.disabledAt)
      )
    )
    .where(
      and(
        arrayContains(schema.oauthClients.grantTypes, [apiKeyGrantType]),
        eq(schema.oauthClients.disabled, false)
      )
    )
    .orderBy(asc(schema.oauthClients.name))
  if (!applications.length) return null
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="outline">
          <KeyRound aria-hidden="true" data-icon="inline-start" />
          Create API key
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        <DropdownMenuGroup>
          {applications.map((application) => (
            <DropdownMenuItem key={application.clientId} asChild>
              <Link href={`/oauth/authorize?api_key=${encodeURIComponent(application.clientId)}`}>
                {application.name}
              </Link>
            </DropdownMenuItem>
          ))}
        </DropdownMenuGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

async function ConnectedApplicationsContent() {
  const session = await getAuthSession()
  if (!session) return null
  const resourceOrganizations = alias(schema.organizations, "resource_organizations")
  const rows = await getDB()
    .select({
      clientId: schema.oauthClients.clientId,
      name: schema.oauthClients.name,
      owner: schema.organizations.name,
      organization: resourceOrganizations.name,
      organizationId: schema.delegationGrants.organizationId,
      scopes: schema.delegationGrants.scopes,
      selection: schema.delegationGrants.selection,
      createdAt: schema.delegationGrants.createdAt,
    })
    .from(schema.delegationGrants)
    .innerJoin(
      schema.oauthClients,
      eq(schema.oauthClients.clientId, schema.delegationGrants.clientId)
    )
    .leftJoin(schema.organizations, eq(schema.organizations.id, schema.oauthClients.referenceId))
    .leftJoin(
      resourceOrganizations,
      eq(resourceOrganizations.id, schema.delegationGrants.organizationId)
    )
    .leftJoin(
      schema.delegationAPIKeys,
      eq(schema.delegationAPIKeys.grantId, schema.delegationGrants.id)
    )
    .where(
      and(
        eq(schema.delegationGrants.userId, session.session.user.id),
        isNull(schema.delegationGrants.revokedAt),
        isNotNull(schema.delegationGrants.approvedAt),
        isNull(schema.delegationAPIKeys.id)
      )
    )
    .orderBy(desc(schema.delegationGrants.createdAt))
  const grouped = new Map<string, ConnectedApplication>()
  for (const row of rows) {
    const current: ConnectedApplication = grouped.get(row.clientId) ?? {
      clientId: row.clientId,
      name: row.name ?? "Application",
      owner: row.owner,
      scopes: [],
      access: [],
      createdAt: row.createdAt.toISOString(),
    }
    current.scopes = [...new Set([...current.scopes, ...row.scopes])]
    current.createdAt = row.createdAt.toISOString()
    grouped.set(row.clientId, current)
    if (!row.selection.models.length && !row.selection.mcp.length) continue
    let access = current.access.find((item) => item.organizationId === row.organizationId)
    if (!access) {
      access = {
        organizationId: row.organizationId,
        organization: row.organization,
        selection: { models: [], mcp: [] },
      }
      current.access.push(access)
    }
    // Combine the display only. Tokens remain bound to their immutable grant.
    for (const model of row.selection.models) {
      if (!access.selection.models.some((item) => item.id === model.id)) {
        access.selection.models.push(model)
      }
    }
    for (const connection of row.selection.mcp) {
      const existing = access.selection.mcp.find((item) => item.id === connection.id)
      if (!existing) {
        access.selection.mcp.push({ ...connection })
        continue
      }
      for (const capability of ["tools", "prompts", "resources"] as const) {
        existing[capability] = [...new Set([...existing[capability], ...connection[capability]])]
      }
    }
  }
  const workspaceIds = [
    ...new Set(
      rows.flatMap((row) =>
        [...row.selection.models, ...row.selection.mcp].map((item) => item.workspace_id)
      )
    ),
  ]
  const workspaces = workspaceIds.length
    ? await getDB()
        .select({ id: schema.workspaces.id, name: schema.workspaces.name })
        .from(schema.workspaces)
        .where(inArray(schema.workspaces.id, workspaceIds))
    : []
  if (!grouped.size && (await applicationKeys(session.session.user.id)).length) return null
  return (
    <ConnectedApplications
      applications={[...grouped.values()]}
      workspaces={Object.fromEntries(workspaces.map((workspace) => [workspace.id, workspace.name]))}
    />
  )
}

const applicationKeys = cache((userId: string) => listAPIKeys({ userId }))

async function ApplicationKeys() {
  const session = await getAuthSession()
  if (!session) return null
  const apiKeys = await applicationKeys(session.session.user.id)
  if (!apiKeys.length) return null
  return (
    <section className="flex min-w-0 flex-col gap-3" aria-labelledby="api-keys">
      <h2 id="api-keys" className="px-4 text-base font-semibold md:px-6">
        API keys
      </h2>
      <APIKeys keys={apiKeys} view="member" />
    </section>
  )
}
