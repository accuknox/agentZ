import { missingRoute } from "@/data/route-memory"
import { cache, Suspense } from "react"
import type { Route } from "next"
import type { Metadata } from "next"
import { redirect } from "next/navigation"

import {
  AdministrationLayout,
  AdministrationLoadingState,
  AdministrationPageHeader,
  AdministrationState,
} from "@/components/administration"
import { AppShell } from "@/components/layout/app-shell"
import { AppSidebar } from "@/features/sidebar/sidebar"
import { AppSidebarSkeleton } from "@/features/sidebar/sidebar-skeleton"
import { ThemeSync } from "@/components/theme-sync"
import { hasClusters } from "@/data/clusters"
import { ensureActiveTenant, resolveOrganizationSlug } from "@/data/organizations"
import { getOrganizationRemoval } from "@/data/retirement"
import { OrganizationRemoval } from "@/features/organizations/organization-removal"
import { RemovalPages } from "@/features/organizations/removal-pages"
import { getCurrentUserPreferences } from "@/data/user-preferences"
import { getWorkspaceDirectory } from "@/data/workspaces"
import { RequestError } from "@/components/request-error"
import { signInURL } from "@/lib/sign-in-redirect"

export const instant = true

export async function generateMetadata({
  params,
}: LayoutProps<"/orgs/[orgSlug]">): Promise<Metadata> {
  const { orgSlug } = await params
  const result = await resolveOrganizationSlug(orgSlug)
  const name = result.kind === "ready" ? result.organization.name : "Organization"
  return {
    title: {
      default: name,
      template: `${name} - %s | AgentZ`,
    },
  }
}

type Props = LayoutProps<"/orgs/[orgSlug]">

export default function OrganizationLayout({ params, children }: Props) {
  return (
    <AppShell
      sidebar={
        <Suspense fallback={<AppSidebarSkeleton scope="organization" />}>
          <OrganizationSidebar params={params} />
        </Suspense>
      }
    >
      <Suspense fallback={<AdministrationLoadingState />}>
        <OrganizationGate params={params}>
          <AdministrationLayout>{children}</AdministrationLayout>
        </OrganizationGate>
      </Suspense>
    </AppShell>
  )
}

const organizationContext = cache(async (orgSlug: string) => {
  const [result, preferences] = await Promise.all([
    loadOrganization(orgSlug),
    getCurrentUserPreferences({ required: false }),
  ])
  return { ...result, preferences }
})

async function loadOrganization(orgSlug: string) {
  const result = await resolveOrganizationSlug(orgSlug)
  if (result.kind === "unauthorized") {
    redirect(signInURL({ returnTo: `/orgs/${orgSlug}` }))
  }
  if (result.kind === "not-found") {
    return missingRoute(`/orgs/${orgSlug}`)
  }

  if (result.kind !== "ready") return result
  const tenantRequest = ensureActiveTenant(result.organization.id)
  // The directory also activates the organization. Avoid racing two session updates on a switch.
  if (result.organizationSession.activeOrganizationId !== result.organization.id)
    await tenantRequest
  const removalRequest = getOrganizationRemoval(result.organization.id)
  const [tenant, workspaceResult, removal] = await Promise.all([
    tenantRequest,
    // The directory redirects to setup when the Tenant is not ready, which a deletion can cause.
    removalRequest.then((removal) =>
      removal ? undefined : getWorkspaceDirectory(result.organization.slug)
    ),
    removalRequest,
  ])
  return { ...result, removal, tenant, workspaceResult }
}

async function OrganizationSidebar({ params }: Pick<Props, "params">) {
  const result = await organizationContext((await params).orgSlug)
  const { organizationSession, preferences } = result
  const common = {
    organizations: organizationSession.organizations,
    user: {
      email: organizationSession.session.user.email,
      image: organizationSession.session.user.image,
      name: organizationSession.session.user.name,
    },
  }
  if (result.kind !== "ready")
    return (
      <AppSidebar
        {...common}
        activeOrganizationId={organizationSession.activeOrganizationId}
        scope={
          result.kind === "disabled"
            ? { kind: "account" }
            : { kind: "no-access", organization: result.organization }
        }
      />
    )
  const { removal, tenant, workspaceResult } = result
  if (!tenant || tenant.error || workspaceResult?.error)
    return <AppSidebar {...common} scope={{ kind: "account" }} />
  if (removal)
    return (
      <AppSidebar
        {...common}
        activeOrganizationId={result.organization.id}
        scope={{
          kind: "removing",
          organization: result.organization,
          showClusters:
            tenant.data.ready &&
            result.organization.superadmin &&
            (await hasClusters(result.organization.id)),
        }}
      />
    )
  if (!tenant.data.ready || !workspaceResult?.directory) return null
  return (
    <AppSidebar
      {...common}
      activeOrganizationId={result.organization.id}
      showTourButton={preferences.showTourButton}
      scope={{
        canCreateWorkspace: workspaceResult.directory.can_create,
        canEnterOrganization: workspaceResult.directory.can_enter_organization,
        kind: "organization",
        mcpConnectionCapabilities: tenant.data.mcp_connection_capabilities,
        inferenceProviderCapabilities: tenant.data.inference_provider_capabilities,
        guardrailPolicyCapabilities: tenant.data.guardrail_policy_capabilities,
        guardrailConnectionCapabilities: tenant.data.guardrail_connection_capabilities,
        guardrailEventCapabilities: tenant.data.guardrail_event_capabilities,
        organization: result.organization,
        showClusters:
          tenant.data.byoc_enabled ||
          (result.organization.superadmin && (await hasClusters(result.organization.id))),
        sandboxCapabilities: tenant.data.sandbox_capabilities,
        skillCapabilities: tenant.data.skill_capabilities,
        workspaces: workspaceResult.directory.workspaces,
      }}
    />
  )
}

async function OrganizationGate({ children, params }: Props) {
  const result = await organizationContext((await params).orgSlug)
  if (result.kind !== "ready") {
    const disabled = result.kind === "disabled"
    return (
      <>
        <ThemeSync theme={result.preferences.theme} />
        <div className="flex min-w-0 flex-1 flex-col gap-6">
          <AdministrationPageHeader title="Organization" />
          <div className="px-4 md:px-6">
            <AdministrationState
              kind="forbidden"
              title={disabled ? "Organization membership disabled" : "Access not assigned"}
              description={
                disabled
                  ? "Your organization membership is disabled."
                  : "You joined this organization, but your Roles and Teams do not grant any permissions yet."
              }
            />
          </div>
        </div>
      </>
    )
  }
  const { removal, tenant, workspaceResult } = result
  if (removal) {
    const outcomes = <OrganizationRemoval orgSlug={result.organization.slug} removal={removal} />
    const progress = (
      <div className="flex min-w-0 flex-1 flex-col gap-6">
        <AdministrationPageHeader title={result.organization.name} />
        {outcomes}
      </div>
    )
    // The Tenant goes last. Its clusters can only be managed while it is ready.
    return (
      <>
        <ThemeSync theme={result.preferences.theme} />
        {removal.completedAt ? (
          progress
        ) : (
          <RemovalPages progress={progress}>
            {tenant?.data?.ready ? (
              <>
                {outcomes}
                {children}
              </>
            ) : null}
          </RemovalPages>
        )}
      </>
    )
  }
  if (!tenant) return <AdministrationState kind="forbidden" />
  if (!tenant.error && !tenant.data.ready)
    redirect(`/orgs/${result.organization.slug}/setting-up` as Route)
  const error = tenant.error ?? workspaceResult?.error
  if (error)
    return (
      <>
        <AdministrationPageHeader title={result.organization.name} />
        <RequestError
          title={
            tenant.error ? "Could not load organization services" : "Could not load workspaces"
          }
          error={error}
        />
      </>
    )
  if (!workspaceResult?.directory) return null
  return (
    <>
      <ThemeSync theme={result.preferences.theme} />
      {children}
    </>
  )
}
