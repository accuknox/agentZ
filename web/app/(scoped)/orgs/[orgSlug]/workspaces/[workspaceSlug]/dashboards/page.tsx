import Link from "next/link"
import { SquarePen } from "lucide-react"
import { Button } from "@/components/ui/button"
import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { connection } from "next/server"
import { Suspense, type ComponentProps } from "react"
import * as z from "zod"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import {
  getDashboardQuery,
  listDashboardsQuery,
  queryDashboardInitial,
} from "@/data/dashboard.queries"
import { resolveWorkspace } from "@/data/workspaces"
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
      <Suspense fallback={<DashboardSkeleton />}>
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
  const listed = await listDashboardsQuery(scope.workspace.id)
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
        title="No dashboards yet"
        description="Ask an agent to build a dashboard from its results. For example, try tracking changes in weekly sales."
        actions={
          <Button asChild>
            <Link
              prefetch={false}
              href={`/orgs/${route.orgSlug}/workspaces/${route.workspaceSlug}/sessions/new`}
            >
              <SquarePen />
              Start a chat
            </Link>
          </Button>
        }
      />
    )

  const selected =
    listed.dashboards.find(
      (dashboard) =>
        dashboard.agent_name === search.agent_name && dashboard.name === search.dashboard_name
    ) ?? listed.dashboards.at(0)
  if (!selected) return <AdministrationState kind="empty" title="No dashboards" />
  const loaded = await getDashboardQuery(scope.workspace.id, selected.agent_name, selected.name)
  if (loaded.error)
    return (
      <AdministrationState
        kind="failed"
        title="Unable to load dashboard"
        description={loaded.error.message}
      />
    )

  if (!search.from || !search.to) await connection()
  const now = dayjs()
  const from = search.from ?? now.startOf("day").toISOString()
  const to = search.to ?? now.endOf("day").toISOString()
  const workspacePath = `/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}`
  return (
    <>
      <RememberRoute />
      {scope.workspace.installation_id && (
        <p className="border-b px-6 py-2 text-sm text-muted-foreground">
          Saved data stays available here. Agents need a connection to the control plane to update
          dashboards or publish new data.
        </p>
      )}
      <Suspense fallback={<DashboardSkeleton dashboard={loaded.dashboard} />}>
        <DashboardData
          dashboard={loaded.dashboard}
          dashboards={listed.dashboards}
          from={from}
          to={to}
          workspaceId={scope.workspace.id}
          workspacePath={workspacePath}
        />
      </Suspense>
    </>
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
    props.dashboard.revision,
    maxPoints
  )
  return (
    <DashboardView
      key={JSON.stringify([
        props.workspaceId,
        props.dashboard.agent_name,
        props.dashboard.name,
        props.dashboard.revision,
        props.from,
        props.to,
      ])}
      {...props}
      initialData={initialData.data}
      initialError={initialData.error}
      maxPoints={maxPoints}
    />
  )
}
