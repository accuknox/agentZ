import { RememberRoute, missingRoute } from "@/data/route-memory"
import type { Metadata, Route } from "next"
import { redirect } from "next/navigation"
import { Suspense } from "react"
import { Shimmer } from "@/components/ai-elements/shimmer"
import { ensureActiveTenant, resolveOrganizationSlug } from "@/data/organizations"
import { signInURL } from "@/lib/sign-in-redirect"
import { RequestError } from "@/components/request-error"
import { FlowPage } from "@/features/auth/auth-page"

export const metadata: Metadata = {
  title: "Setting up",
}

export default function OrganizationProvisioningPage({
  params,
}: {
  params: Promise<{ orgSlug: string }>
}) {
  return (
    <FlowPage>
      <Suspense
        fallback={<Shimmer className="mt-10">Checking Organisation provisioning...</Shimmer>}
      >
        <OrganizationProvisioning params={params} />
      </Suspense>
    </FlowPage>
  )
}

async function OrganizationProvisioning({ params }: { params: Promise<{ orgSlug: string }> }) {
  const { orgSlug } = await params
  const scope = await resolveOrganizationSlug(orgSlug)
  if (scope.kind === "unauthorized") {
    redirect(signInURL({ returnTo: `/orgs/${orgSlug}/setting-up` }))
  }
  if (scope.kind !== "ready") {
    return missingRoute()
  }
  const tenant = await ensureActiveTenant(scope.organization.id)
  if (!tenant) return missingRoute()
  if (tenant.error)
    return (
      <RequestError
        className="mt-10"
        title="Could not check organization setup"
        error={tenant.error}
      />
    )
  if (tenant.data.ready) {
    redirect(`/orgs/${scope.organization.slug}` as Route)
  }

  return (
    <>
      <RememberRoute />
      <meta httpEquiv="refresh" content="2" />
      <Shimmer className="mt-10">We are provisioning this Organisation.</Shimmer>
    </>
  )
}
