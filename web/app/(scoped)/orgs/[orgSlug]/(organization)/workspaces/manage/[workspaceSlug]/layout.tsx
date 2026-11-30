import { RequestError } from "@/components/request-error"
import { missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import type { Route } from "next"
import type { Metadata } from "next"
import Link from "next/link"
import { ExternalLink } from "lucide-react"
import { AdministrationLoadingState, AdministrationState } from "@/components/administration"
import { Status, statuses } from "@/components/status"
import { RouteTabs, type RouteTab } from "@/components/route-tabs"
import { Button } from "@/components/ui/button"
import { SidebarTrigger } from "@/components/ui/sidebar"
import { getWorkspaceScope } from "@/data/workspaces"

export async function generateMetadata({
  params,
}: LayoutProps<"/orgs/[orgSlug]/workspaces/manage/[workspaceSlug]">): Promise<Metadata> {
  const { orgSlug, workspaceSlug } = await params
  const scope = await getWorkspaceScope(orgSlug, workspaceSlug)
  if (scope.kind !== "ready") return { title: "Workspace" }
  return {
    title: {
      default: scope.workspace.name,
      template: `${scope.workspace.name} - %s | AgentZ`,
    },
  }
}

export default function ManageWorkspaceLayout(
  props: LayoutProps<"/orgs/[orgSlug]/workspaces/manage/[workspaceSlug]">
) {
  return (
    <Suspense fallback={<AdministrationLoadingState />}>
      <ManageWorkspaceContent {...props} />
    </Suspense>
  )
}

async function ManageWorkspaceContent({
  children,
  params,
}: LayoutProps<"/orgs/[orgSlug]/workspaces/manage/[workspaceSlug]">) {
  const { orgSlug, workspaceSlug } = await params
  const scope = await getWorkspaceScope(orgSlug, workspaceSlug)
  if (scope.kind === "error")
    return <RequestError title="Could not load this workspace" error={scope.error} />
  if (scope.scope.kind !== "ready" || !scope.scope.organization.superadmin) {
    return <AdministrationState kind="forbidden" />
  }
  if (scope.kind !== "ready") return missingRoute()

  const root = `/orgs/${orgSlug}/workspaces/manage/${workspaceSlug}`
  const tabs = [
    { href: root as Route, label: "General" },
    {
      activePath: `${root}/inherited` as Route,
      href: `${root}/inherited/skills` as Route,
      label: "Inherited Resources",
    },
  ] satisfies RouteTab[]

  return (
    <div className="flex min-w-0 flex-col gap-6">
      <header className="flex min-w-0 flex-col gap-4 px-4 pt-4 md:px-6 md:pt-6">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="flex min-w-0 items-start gap-2">
            <SidebarTrigger className="mt-0.5 shrink-0" />
            <div className="min-w-0">
              <div className="flex items-center gap-2">
                <h1 className="truncate text-2xl font-semibold" title={scope.workspace.name}>
                  {scope.workspace.name}
                </h1>
                <Status {...statuses.workspace[scope.workspace.state]} />
              </div>
              <p className="mt-1 text-sm text-muted-foreground">Workspace administration</p>
            </div>
          </div>
          {scope.workspace.state === "ready" ? (
            <Button asChild variant="outline">
              <Link href={`/orgs/${orgSlug}/workspaces/${workspaceSlug}/agents` as Route}>
                Open Workspace
                <ExternalLink data-icon="inline-end" />
              </Link>
            </Button>
          ) : null}
        </div>
        <RouteTabs label="Workspace administration" tabs={tabs} />
      </header>
      <Suspense fallback={<AdministrationLoadingState />}>{children}</Suspense>
    </div>
  )
}
