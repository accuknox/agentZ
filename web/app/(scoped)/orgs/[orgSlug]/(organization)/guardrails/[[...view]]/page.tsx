import { GuardrailsSkeleton } from "@/features/guardrails/guardrails-skeleton"
import { RequestError } from "@/components/request-error"
import { Suspense } from "react"
import { RememberRoute } from "@/data/route-memory"
import { AdministrationState } from "@/components/administration"
import { GuardrailsPage } from "@/features/guardrails/guardrails-page"
import { ensureActiveTenant, resolveOrganizationSlug } from "@/data/organizations"

type Props = PageProps<"/orgs/[orgSlug]/guardrails/[[...view]]">

export default function OrganizationGuardrailsPage(props: Props) {
  return (
    <Suspense fallback={<GuardrailsSkeleton />}>
      <OrganizationGuardrails {...props} />
    </Suspense>
  )
}

async function OrganizationGuardrails({ params, searchParams }: Props) {
  const [{ orgSlug, view }, search] = await Promise.all([params, searchParams])
  const result = await resolveOrganizationSlug(orgSlug)
  if (result.kind !== "ready") return <AdministrationState kind="forbidden" />
  const tenant = await ensureActiveTenant(result.organization.id)
  if (!tenant) return <AdministrationState kind="forbidden" />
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
        searchParams={search}
        view={view ?? []}
      />
    </>
  )
}
