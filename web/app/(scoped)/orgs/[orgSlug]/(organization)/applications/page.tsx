import { FieldContent, FieldDescription, FieldLabel } from "@/components/ui/field"
import { RememberRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { and, asc, eq, isNull } from "drizzle-orm"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { Skeleton } from "@/components/ui/skeleton"
import { listAPIKeys } from "@/data/delegations"
import { resolveOrganizationSlug } from "@/data/organizations"
import { getDB, schema } from "@/db"
import { Applications, ApplicationsGridSkeleton } from "@/features/applications/applications"

export const metadata = { title: "Applications" }

type Props = PageProps<"/orgs/[orgSlug]/applications">

export default function ApplicationsPage(props: Props) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader title="Applications" />
      <Suspense
        fallback={
          <div
            aria-label="Loading applications"
            className="flex min-w-0 flex-col gap-8 px-4 pb-6 md:px-6"
            role="status"
          >
            <div className="flex max-w-4xl items-start gap-2">
              <FieldContent>
                <FieldLabel>Resource delegation</FieldLabel>
                <FieldDescription>
                  Allow members to grant external apps access to this organization&apos;s models and
                  MCP capabilities. Members need the &quot;Use externally&quot; permission in the
                  workspace. Turning this off revokes existing resource access. Turning it back on
                  requires fresh consent.
                </FieldDescription>
              </FieldContent>
              <Skeleton className="h-[18.4px] w-8 shrink-0 rounded-full" />
            </div>
            <div className="flex min-w-0 flex-col gap-5">
              <div className="flex flex-wrap items-start justify-between gap-3">
                <div className="flex min-w-0 flex-col gap-1">
                  <div className="flex h-6 items-center">
                    <Skeleton className="h-4 w-48" />
                  </div>
                  <div className="flex h-5 items-center">
                    <Skeleton className="h-3.5 w-80 max-w-full" />
                  </div>
                </div>
                <Skeleton className="h-8 w-38" />
              </div>
              <ApplicationsGridSkeleton />
            </div>
          </div>
        }
      >
        <ApplicationsContent {...props} />
      </Suspense>
    </div>
  )
}

async function ApplicationsContent({ params }: Props) {
  const { orgSlug } = await params
  const result = await resolveOrganizationSlug(orgSlug)
  if (result.kind !== "ready") return null
  if (!result.organization.superadmin) return <AdministrationState kind="forbidden" />
  const [clients, [setting], origins, apiKeys] = await Promise.all([
    getDB()
      .select({
        clientId: schema.oauthClients.clientId,
        name: schema.oauthClients.name,
        redirectUris: schema.oauthClients.redirectUris,
        scopes: schema.oauthClients.scopes,
        tokenEndpointAuthMethod: schema.oauthClients.tokenEndpointAuthMethod,
        applicationType: schema.oauthClients.applicationType,
        grantTypes: schema.oauthClients.grantTypes,
        disabled: schema.oauthClients.disabled,
      })
      .from(schema.oauthClients)
      .leftJoin(
        schema.externalAgents,
        eq(schema.externalAgents.clientId, schema.oauthClients.clientId)
      )
      .where(
        and(
          eq(schema.oauthClients.referenceId, result.organization.id),
          isNull(schema.externalAgents.clientId)
        )
      )
      .orderBy(asc(schema.oauthClients.createdAt)),
    getDB()
      .select({ enabled: schema.organizationDelegation.enabled })
      .from(schema.organizationDelegation)
      .where(eq(schema.organizationDelegation.organizationId, result.organization.id)),
    getDB()
      .select({
        clientId: schema.oauthClientOrigins.clientId,
        origin: schema.oauthClientOrigins.origin,
      })
      .from(schema.oauthClientOrigins)
      .innerJoin(
        schema.oauthClients,
        eq(schema.oauthClients.clientId, schema.oauthClientOrigins.clientId)
      )
      .where(eq(schema.oauthClients.referenceId, result.organization.id))
      .orderBy(asc(schema.oauthClientOrigins.origin)),
    listAPIKeys({ organizationId: result.organization.id }),
  ])
  return (
    <>
      <RememberRoute />
      <Applications
        organizationId={result.organization.id}
        clients={clients.map((client) => ({
          ...client,
          authorizedOrigins: origins
            .filter((entry) => entry.clientId === client.clientId)
            .map((entry) => entry.origin),
        }))}
        delegationEnabled={setting?.enabled ?? false}
        apiKeys={apiKeys}
      />
    </>
  )
}
