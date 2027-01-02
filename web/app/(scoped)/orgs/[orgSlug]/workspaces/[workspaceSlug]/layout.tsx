import { FileWorkspaceProvider } from "@/features/chat/file-workspace-store"
import { missingRoute } from "@/data/route-memory"
import { PageSelectionProvider } from "@/components/page-selection"
import { getSelectionHistory } from "@/data/page-selection"
import { CodingActivity } from "@/features/coding/coding-activity"
import { Suspense } from "react"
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
import { getCurrentUserPreferences } from "@/data/user-preferences"
import { getWorkspaceScope, resolveWorkspace } from "@/data/workspaces"
import { signInURL } from "@/lib/sign-in-redirect"
import { WorkspaceFeatures, WorkspaceHealthBanner } from "@/features/workspaces/workspace-health"
import { WorkspaceState } from "@/features/workspaces/workspace-state"
import { ChatActivityProvider } from "@/features/chat/display"
import { RequestError } from "@/components/request-error"

export async function generateMetadata({
  params,
}: LayoutProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]">): Promise<Metadata> {
  const { orgSlug, workspaceSlug } = await params
  const result = await resolveWorkspace(orgSlug, workspaceSlug)
  const name = result.kind === "ready" ? result.workspace.name : "Workspace"
  return {
    title: {
      default: name,
      template: `${name} - %s | AgentZ`,
    },
  }
}

export default function WorkspaceLayout(
  props: LayoutProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]">
) {
  return (
    <Suspense
      fallback={
        <AppShell sidebar={<AppSidebarSkeleton scope="workspace" />}>
          <AdministrationLoadingState />
        </AppShell>
      }
    >
      <WorkspaceContent {...props} />
    </Suspense>
  )
}

async function WorkspaceContent({
  children,
  params,
}: LayoutProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]">) {
  const { orgSlug, workspaceSlug } = await params
  const [result, preferences, history] = await Promise.all([
    getWorkspaceScope(orgSlug, workspaceSlug),
    getCurrentUserPreferences({ required: false }),
    getSelectionHistory(),
  ])
  if (result.scope.kind === "unauthorized") {
    redirect(signInURL({ returnTo: `/orgs/${orgSlug}/workspaces/${workspaceSlug}` }))
  }
  if (result.scope.kind === "not-found") {
    return missingRoute(`/orgs/${orgSlug}`)
  }
  if (result.kind === "not-found") {
    return missingRoute(`/orgs/${orgSlug}/workspaces/${workspaceSlug}`)
  }

  if (result.kind === "error") {
    return (
      <AppShell
        sidebar={
          <AppSidebar
            scope={{ kind: "account" }}
            user={result.scope.organizationSession.session.user}
            organizations={result.scope.organizationSession.organizations}
          />
        }
      >
        <AdministrationPageHeader title="Workspace" />
        <RequestError title="Could not load this workspace" error={result.error} />
      </AppShell>
    )
  }
  if (result.scope.kind === "disabled" || result.scope.kind === "zero-access") {
    const { organizationSession } = result.scope
    const noAccessOrganization =
      result.scope.kind === "zero-access" ? result.scope.organization : undefined
    return (
      <>
        <ThemeSync theme={preferences.theme} />
        <AppShell
          sidebar={
            <AppSidebar
              activeOrganizationId={organizationSession.activeOrganizationId}
              organizations={organizationSession.organizations}
              scope={
                noAccessOrganization
                  ? { kind: "no-access", organization: noAccessOrganization }
                  : { kind: "account" }
              }
              user={{
                email: organizationSession.session.user.email,
                image: organizationSession.session.user.image,
                name: organizationSession.session.user.name,
              }}
            />
          }
        >
          <div className="flex min-w-0 flex-1 flex-col gap-6">
            <AdministrationPageHeader title="Workspace" />
            <div className="px-4 md:px-6">
              {noAccessOrganization ? (
                <AdministrationState
                  description="No role or team grants workspace access."
                  kind="forbidden"
                  title="Access not assigned"
                />
              ) : (
                <AdministrationState
                  description="Your organization membership is disabled."
                  kind="forbidden"
                  title="Organization membership disabled"
                />
              )}
            </div>
          </div>
        </AppShell>
      </>
    )
  }
  if (result.kind !== "ready") {
    return missingRoute(`/orgs/${orgSlug}/workspaces/${workspaceSlug}`)
  }

  const root = `/orgs/${result.scope.organization.slug}/workspaces/${result.workspace.slug}`
  const selectionScope = JSON.stringify([
    result.scope.organizationSession.session.user.id,
    result.scope.organization.id,
    result.workspace.id,
  ])
  const selectionHistory = history.filter(([scope]) => scope === selectionScope)
  const placed = Boolean(result.workspace.installation_id) && result.workspace.state === "ready"
  let content = children
  if (placed) {
    content = <WorkspaceFeatures workspaceId={result.workspace.id}>{children}</WorkspaceFeatures>
  }
  if (result.workspace.state !== "ready") {
    content = (
      <>
        <AdministrationPageHeader title={result.workspace.name} />
        <WorkspaceState
          canRetry={result.scope.organization.superadmin}
          orgSlug={result.scope.organization.slug}
          workspace={result.workspace}
        />
      </>
    )
  }
  return (
    <PageSelectionProvider
      key={selectionScope}
      scope={selectionScope}
      basePath={root}
      initialHistory={selectionHistory}
    >
      <ThemeSync theme={preferences.theme} />
      <FileWorkspaceProvider>
        <ChatActivityProvider
          workspaceType={result.workspace.type}
          showReasoningAndTools={preferences.showReasoningAndTools}
          followUpBehavior={preferences.followUpBehavior}
        >
          <AppShell
            sidebar={
              <AppSidebar
                activeOrganizationId={result.scope.organization.id}
                showTourButton={preferences.showTourButton}
                organizations={result.scope.organizationSession.organizations}
                scope={{
                  canCreateWorkspace: result.directory.can_create,
                  canEnterOrganization: result.directory.can_enter_organization,
                  kind: "workspace",
                  organization: result.scope.organization,
                  workspace: result.workspace,
                  workspaces: result.directory.workspaces,
                }}
                user={{
                  email: result.scope.organizationSession.session.user.email,
                  image: result.scope.organizationSession.session.user.image,
                  name: result.scope.organizationSession.session.user.name,
                }}
              />
            }
          >
            {result.workspace.type === "coding" && result.workspace.state === "ready" ? (
              <CodingActivity workspaceId={result.workspace.id} />
            ) : null}
            {placed ? <WorkspaceHealthBanner workspaceId={result.workspace.id} /> : null}
            <AdministrationLayout>{content}</AdministrationLayout>
          </AppShell>
        </ChatActivityProvider>
      </FileWorkspaceProvider>
    </PageSelectionProvider>
  )
}
