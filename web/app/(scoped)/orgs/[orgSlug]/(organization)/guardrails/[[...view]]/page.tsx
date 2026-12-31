import { GuardrailsSkeleton } from "@/features/guardrails/guardrails-skeleton"
import { ClusterFeatures } from "@/components/cluster-features"
import { RequestError } from "@/components/request-error"
import { Suspense } from "react"
import { RememberRoute } from "@/data/route-memory"
import { AdministrationState } from "@/components/administration"
import { GuardrailsPage } from "@/features/guardrails/guardrails-page"
import { notFound } from "next/navigation"
import { resolveResourceTarget } from "@/data/resource-target"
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
  const target = await resolveResourceTarget(result.organization, search.cluster)
  if (!target) notFound()
  const restrictions = target.cluster?.readOnly
    ? { create: false, modify: false, delete: false }
    : {}
  return (
    <ClusterFeatures
      feature="Guardrails"
      placement={target.cluster?.name}
      unavailable={target.unavailable}
    >
      <RememberRoute />
      <GuardrailsPage
        orgSlug={orgSlug}
        basePath={`/orgs/${orgSlug}/guardrails`}
        canAdminister={result.organization.superadmin}
        cluster={target.cluster}
        clusters={target.clusters}
        organizationId={result.organization.id}
        connectionCapabilities={{
          ...tenant.data.guardrail_connection_capabilities,
          ...restrictions,
        }}
        eventCapabilities={tenant.data.guardrail_event_capabilities}
        policyCapabilities={{ ...tenant.data.guardrail_policy_capabilities, ...restrictions }}
        searchParams={search}
        view={view ?? []}
      />
    </ClusterFeatures>
  )
}
