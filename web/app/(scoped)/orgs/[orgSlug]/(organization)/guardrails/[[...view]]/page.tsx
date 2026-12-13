import { GuardrailsSkeleton } from "@/features/guardrails/guardrails-skeleton"
import { RequestError } from "@/components/request-error"
import { Suspense } from "react"
import { connection } from "next/server"
import { RememberRoute } from "@/data/route-memory"
import { AdministrationState } from "@/components/administration"
import { GuardrailsPage } from "@/features/guardrails/guardrails-page"
import { activateOrganization, resolveOrganizationSlug } from "@/data/organizations"
import { ensureTenant } from "@/lib/gateway/client"
import { getGatewayServerClient } from "@/lib/gateway/server-client"

type Props = PageProps<"/orgs/[orgSlug]/guardrails/[[...view]]">

export default function OrganizationGuardrailsPage(props: Props) {
  return (
    <Suspense fallback={<GuardrailsSkeleton />}>
      <OrganizationGuardrails {...props} />
    </Suspense>
  )
}

async function OrganizationGuardrails({ params, searchParams }: Props) {
  await connection()
  const { orgSlug, view } = await params
  const result = await resolveOrganizationSlug(orgSlug)
  if (result.kind !== "ready") return <AdministrationState kind="forbidden" />
  await activateOrganization(result.organization.id)
  const tenant = await ensureTenant({ client: getGatewayServerClient() })
  if (tenant.error)
    return <RequestError title="Could not load guardrail settings" error={tenant.error} />
  return (
    <>
      <RememberRoute />
      <GuardrailsPage
        orgSlug={orgSlug}
        basePath={`/orgs/${orgSlug}/guardrails`}
        canAdminister={result.organization.superadmin}
        connectionCapabilities={tenant.data.guardrail_connection_capabilities}
        eventCapabilities={tenant.data.guardrail_event_capabilities}
        policyCapabilities={tenant.data.guardrail_policy_capabilities}
        searchParams={await searchParams}
        view={view ?? []}
      />
    </>
  )
}
