import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { AdministrationLoadingState, AdministrationState } from "@/components/administration"
import { activateOrganization, resolveOrganizationSlug } from "@/data/organizations"
import { ensureTenant } from "@/lib/gateway/client"
import { getGatewayServerClient } from "@/lib/gateway/server-client"
import SandboxesPage from "@/app/(app)/sandboxes/sandbox-page"

export const metadata = { title: "Sandboxes" }

export default function OrganizationSandboxesPage(props: PageProps<"/orgs/[orgSlug]/sandboxes">) {
  return (
    <Suspense fallback={<AdministrationLoadingState scope title="Sandboxes" />}>
      <OrganizationSandboxesContent {...props} />
    </Suspense>
  )
}

async function OrganizationSandboxesContent({
  params,
  searchParams,
}: PageProps<"/orgs/[orgSlug]/sandboxes">) {
  const { orgSlug } = await params
  const scope = await resolveOrganizationSlug(orgSlug)
  if (scope.kind !== "ready") return <AdministrationState kind="forbidden" />
  await activateOrganization(scope.organization.id)
  const tenant = await ensureTenant({ client: getGatewayServerClient() })
  if (tenant.error) return <RequestError title="Could not load sandboxes" error={tenant.error} />
  if (!tenant.data.sandbox_capabilities.read) return <AdministrationState kind="forbidden" />

  return (
    <>
      <RememberRoute />
      <SandboxesPage
        basePath={`/orgs/${scope.organization.slug}/sandboxes`}
        capabilities={tenant.data.sandbox_capabilities}
        pageScope={{ kind: "organization", organizationName: scope.organization.name }}
        searchParams={searchParams}
      />
    </>
  )
}
