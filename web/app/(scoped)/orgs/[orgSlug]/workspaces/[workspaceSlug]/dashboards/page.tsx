import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { Suspense, type ComponentProps } from "react"
import * as z from "zod"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import {
  getDashboardCachedQuery,
  listDashboardsCachedQuery,
  queryDashboardInitial,
} from "@/data/dashboard.queries"
import { resolveWorkspace } from "@/data/workspaces"
import { Spinner } from "@/components/ui/spinner"
import { dayjs } from "@/lib/format"
import { DashboardSkeleton } from "@/features/dashboards/dashboard-skeleton"
import { DashboardView } from "@/features/dashboards/dashboard-view"

export const metadata: Metadata = { title: "Dashboards" }

const searchSchema = z.object({
  agent_name: z.string().optional(),
  dashboard_name: z.string().optional(),
  from: z.iso.datetime().optional(),
  to: z.iso.datetime().optional(),
})

export default function DashboardsPage(
  props: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/dashboards">
) {
  return (
    <div className="flex min-w-0 flex-1 flex-col">
      <AdministrationPageHeader title="Dashboards" />
      <Suspense
        fallback={
          <div
            role="status"
            aria-label="Loading dashboards"
            className="grid flex-1 place-items-center"
          >
            <Spinner className="text-muted-foreground" />
          </div>
        }
      >
        <DashboardContent {...props} />
      </Suspense>
    </div>
  )
}

async function DashboardContent({
  params,
  searchParams,
}: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/dashboards">) {
  const route = await params
  const scope = await resolveWorkspace(route.orgSlug, route.workspaceSlug)
  if (scope.kind === "error")
    return <RequestError title="Could not load this workspace" error={scope.error} />
  if (scope.kind !== "ready" || scope.workspace.type === "coding") notFound()
  const parsed = searchSchema.safeParse(await searchParams)
  const search = parsed.success ? parsed.data : {}
  const listed = await listDashboardsCachedQuery(scope.workspace.id)
  if (listed.error)
    return (
      <AdministrationState
        kind="failed"
        title="Unable to load dashboards"
        description={listed.error.message}
      />
    )
  if (listed.dashboards.length === 0)
    return (
      <AdministrationState
        kind="empty"
        title="No dashboards"
        description="Ask an agent to create a dashboard from its results."
      />
    )

  const selected =
    listed.dashboards.find(
      (dashboard) =>
        dashboard.agent_name === search.agent_name && dashboard.name === search.dashboard_name
    ) ?? listed.dashboards.at(0)
  if (!selected) return <AdministrationState kind="empty" title="No dashboards" />
  const loaded = await getDashboardCachedQuery(
    scope.workspace.id,
    selected.agent_name,
    selected.name
  )
  if (loaded.error)
    return (
      <AdministrationState
        kind="failed"
        title="Unable to load dashboard"
        description={loaded.error.message}
      />
    )

  const now = dayjs()
  const from = search.from ?? now.startOf("day").toISOString()
  const to = search.to ?? now.endOf("day").toISOString()
  const workspacePath = `/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}`
  return (
    <Suspense fallback={<DashboardSkeleton dashboard={loaded.dashboard} />}>
      <RememberRoute />
      <DashboardData
        dashboard={loaded.dashboard}
        dashboards={listed.dashboards}
        from={from}
        to={to}
        workspaceId={scope.workspace.id}
        workspacePath={workspacePath}
      />
    </Suspense>
  )
}

async function DashboardData(
  props: Omit<ComponentProps<typeof DashboardView>, "initialData" | "initialError" | "maxPoints">
) {
  const scatterCount = props.dashboard.widgets.filter((widget) => widget.kind === "scatter").length
  const maxPoints = Math.min(240, Math.max(60, Math.floor(1440 / Math.max(scatterCount, 1))))
  const initialData = await queryDashboardInitial(
    props.workspaceId,
    props.dashboard.agent_name,
    props.dashboard.name,
    props.from,
    props.to,
    maxPoints
  )
  return (
    <>
      <RememberRoute />
      <DashboardView
        key={JSON.stringify([
          props.workspaceId,
          props.dashboard.agent_name,
          props.dashboard.name,
          props.from,
          props.to,
        ])}
        {...props}
        initialData={initialData.data}
        initialError={initialData.error}
        maxPoints={maxPoints}
      />
    </>
  )
}
