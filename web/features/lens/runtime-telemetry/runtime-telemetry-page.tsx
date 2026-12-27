import { RememberRoute } from "@/data/route-memory"
import { RequestError } from "@/components/request-error"
import { cache, Suspense } from "react"
import { EventsChart } from "@/components/events-chart"
import { EventsChartSkeleton } from "@/components/events-chart-skeleton"
import { AdministrationState } from "@/components/administration"
import * as z from "zod"
import { resolvePageSelection, type ResolvedPageSelection } from "@/data/page-selection"
import { RememberPageSelection } from "@/components/page-selection"
import type { RuntimeTelemetryTab } from "@/data/types"
import { listTelemetrySummary } from "@/features/lens/queries"
import { serverCall } from "@/data/gateway"
import { LensFilters } from "@/features/lens/lens-filters"
import { LensFiltersSkeleton } from "@/features/lens/lens-filters-skeleton"
import { lensDateRange, type LensDateRange } from "@/features/lens/search-params"
import { searchParamStringSchema } from "@/lib/search-params"
import { resolveWorkspace } from "@/data/workspaces"
import { ActivityGapNotice } from "@/features/lens/content-gap"
import { TelemetrySummaryTable } from "./summary-table"

const telemetrySearchParamsSchema = z.object({
  agent_name: searchParamStringSchema,
  from: searchParamStringSchema,
  to: searchParamStringSchema,
  telemetry_page_token: searchParamStringSchema,
})

type TelemetryPageProps =
  PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/lens/runtime-telemetry">

// The chart and the first table page read the same summary page.
const loadTelemetry = cache(
  (
    tab: RuntimeTelemetryTab,
    agentName: string,
    from: string,
    to: string,
    workspaceId: string,
    pageToken: string | undefined
  ) => listTelemetrySummary(tab, { agentName, from, to, pageToken }, serverCall(workspaceId))
)

export function RuntimeTelemetryPage(props: TelemetryPageProps & { tab: RuntimeTelemetryTab }) {
  return (
    <Suspense
      fallback={
        <div className="flex min-w-0 flex-1 flex-col">
          <LensFiltersSkeleton />
          <EventsChartSkeleton />
          <TelemetrySummaryTable tab={props.tab} />
        </div>
      }
    >
      <WorkspaceTelemetry {...props} />
    </Suspense>
  )
}

async function WorkspaceTelemetry({
  tab,
  params,
  searchParams,
}: TelemetryPageProps & { tab: RuntimeTelemetryTab }) {
  const { orgSlug, workspaceSlug } = await params
  const workspace = await resolveWorkspace(orgSlug, workspaceSlug)
  if (workspace.kind === "error")
    return <RequestError title="Could not load this workspace" error={workspace.error} />
  if (workspace.kind !== "ready") {
    return (
      <RequestError
        title="Could not load runtime telemetry"
        description="Workspace is unavailable"
      />
    )
  }
  if (!workspace.workspace.capabilities.observability.read) {
    return <AdministrationState kind="forbidden" />
  }

  const search = telemetrySearchParamsSchema.parse(await searchParams)
  const resolved = { ...search, range: lensDateRange(search.from, search.to) }
  const selection = resolvePageSelection(
    workspace,
    tab === "process" ? "lens/runtime-telemetry" : `lens/runtime-telemetry/${tab}`,
    search
  )
  const workspaceId = workspace.workspace.id

  return (
    <div className="flex min-w-0 flex-1 flex-col">
      <Suspense fallback={<LensFiltersSkeleton />}>
        <Filters searchParams={resolved} selection={selection} />
      </Suspense>
      <Suspense
        fallback={
          <>
            <EventsChartSkeleton />
            <TelemetrySummaryTable tab={tab} />
          </>
        }
      >
        <TelemetryContent
          tab={tab}
          searchParams={resolved}
          selection={selection}
          workspaceId={workspaceId}
        />
      </Suspense>
    </div>
  )
}

async function TelemetryContent({
  tab,
  searchParams: params,
  workspaceId,
  selection,
}: {
  tab: RuntimeTelemetryTab
  searchParams: ResolvedTelemetrySearchParams
  workspaceId: string
  selection: Promise<ResolvedPageSelection>
}) {
  const { selected, requested, error } = await selection
  const agentName = selected.agent_name
  const range = params.range
  const pageToken =
    selected.agent_name === requested.agent_name ? params.telemetry_page_token : undefined
  if (error) {
    return <RequestError title="Could not load runtime telemetry" error={error} />
  }
  if (range.error)
    return <RequestError resetFilters title="That date range is out of reach" error={range.error} />

  if (!agentName) {
    return (
      <AdministrationState
        description="Runtime telemetry appears for agents you can access in this workspace."
        kind="empty"
        title="No agents"
      />
    )
  }

  return (
    <>
      <Suspense
        key={`chart-${tab}-${agentName}-${range.from}-${range.to}`}
        fallback={<EventsChartSkeleton />}
      >
        <Chart load={loadTelemetry(tab, agentName, range.from, range.to, workspaceId, undefined)} />
      </Suspense>
      <Suspense
        key={`table-${tab}-${agentName}-${range.from}-${range.to}-${pageToken ?? ""}`}
        fallback={<TelemetrySummaryTable tab={tab} />}
      >
        <Table
          tab={tab}
          load={loadTelemetry(tab, agentName, range.from, range.to, workspaceId, pageToken)}
        />
      </Suspense>
    </>
  )
}

type TelemetryLoad = ReturnType<typeof loadTelemetry>

async function Chart({ load }: { load: TelemetryLoad }) {
  const result = await load
  if (result.error) {
    return <RequestError title="Could not load runtime telemetry" error={result.error} />
  }
  return <EventsChart data={result.data.chart} />
}

async function Table({ tab, load }: { tab: RuntimeTelemetryTab; load: TelemetryLoad }) {
  const result = await load
  if (result.error) {
    return <RequestError title="Could not load runtime telemetry" error={result.error} />
  }
  return (
    <>
      {result.data.gap ? (
        <div className="px-4 py-4 md:px-6">
          <ActivityGapNotice gap={result.data.gap} />
        </div>
      ) : null}
      <TelemetrySummaryTable tab={tab} data={result.data} />
    </>
  )
}

async function Filters({
  searchParams: params,
  selection,
}: {
  searchParams: ResolvedTelemetrySearchParams
  selection: Promise<ResolvedPageSelection>
}) {
  const state = await selection
  return (
    <>
      {!state.error ? <RememberRoute /> : null}
      <RememberPageSelection {...state} />
      <LensFilters
        workspaceId={state.workspaceId}
        agents={state.agents}
        selectedAgentName={state.selected.agent_name}
        from={params.range.from}
        to={params.range.to}
      />
    </>
  )
}

type ResolvedTelemetrySearchParams = z.output<typeof telemetrySearchParamsSchema> & {
  range: LensDateRange
}
