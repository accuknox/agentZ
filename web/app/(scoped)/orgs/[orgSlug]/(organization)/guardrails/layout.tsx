import { Suspense } from "react"
import { GuardrailsHeader, GuardrailsHeaderSkeleton } from "@/features/guardrails/guardrails-layout"
import { ensureActiveTenant, resolveOrganizationSlug } from "@/data/organizations"

export const metadata = { title: "Guardrails" }

export default function OrganizationGuardrailsLayout(
  props: LayoutProps<"/orgs/[orgSlug]/guardrails">
) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <Suspense fallback={<GuardrailsHeaderSkeleton workspace={false} />}>
        <OrganizationGuardrails {...props} />
      </Suspense>
      {props.children}
    </div>
  )
}

async function OrganizationGuardrails(props: LayoutProps<"/orgs/[orgSlug]/guardrails">) {
  const { params } = props

  const { orgSlug } = await params
  const result = await resolveOrganizationSlug(orgSlug)
  if (result.kind !== "ready") return null
  const tenant = await ensureActiveTenant(result.organization.id)
  if (!tenant || tenant.error) return null
  return (
    <GuardrailsHeader
      basePath={`/orgs/${orgSlug}/guardrails`}
      canAdminister={result.organization.superadmin}
      connectionCapabilities={tenant.data.guardrail_connection_capabilities}
      eventCapabilities={tenant.data.guardrail_event_capabilities}
      pageScope={{ kind: "organization", organizationName: result.organization.name }}
      policyCapabilities={tenant.data.guardrail_policy_capabilities}
    />
  )
}
