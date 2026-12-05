import { RememberRoute, missingRoute } from "@/data/route-memory"
import type { Metadata, Route } from "next"
import { redirect } from "next/navigation"
import { Suspense } from "react"
import { Shimmer } from "@/components/ai-elements/shimmer"
import { activateOrganization, resolveOrganizationSlug } from "@/data/organizations"
import { ensureTenant } from "@/lib/gateway/client"
import { getGatewayServerClient } from "@/lib/gateway/server-client"
import { signInURL } from "@/lib/sign-in-redirect"
import { RequestError } from "@/components/request-error"
import { FlowPage } from "@/components/auth/auth-page"

export const metadata: Metadata = {
  title: "Setting up",
}

export default function OrganizationProvisioningPage({
  params,
}: {
  params: Promise<{ orgSlug: string }>
}) {
  return (
    <Suspense
      fallback={
        <FlowPage>
          <Shimmer className="mt-10">Checking Organisation provisioning...</Shimmer>
        </FlowPage>
      }
    >
      <OrganizationProvisioning params={params} />
    </Suspense>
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
  await activateOrganization(scope.organization.id)
  const tenant = await ensureTenant({
    client: getGatewayServerClient(),
  })
  if (tenant.error)
    return (
      <FlowPage>
        <RequestError
          className="mt-10"
          title="Could not check organization setup"
          error={tenant.error}
        />
      </FlowPage>
    )
  if (tenant.data.ready) {
    redirect(`/orgs/${scope.organization.slug}` as Route)
  }

  return (
    <FlowPage>
      <RememberRoute />
      <meta httpEquiv="refresh" content="2" />
      <Shimmer className="mt-10">We are provisioning this Organisation.</Shimmer>
    </FlowPage>
  )
}
