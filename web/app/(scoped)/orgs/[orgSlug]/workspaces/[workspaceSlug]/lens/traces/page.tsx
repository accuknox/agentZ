import { RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { Suspense } from "react"
import * as z from "zod"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { EventsChart } from "@/components/events-chart"
import { EventsChartSkeleton } from "@/components/events-chart-skeleton"
import { resolvePageSelection, type ResolvedPageSelection } from "@/data/page-selection"
import { RememberPageSelection } from "@/components/page-selection"
import { findTrace, getTraceChart, listTraces } from "@/features/lens/queries"
import { getGatewayServerClient } from "@/lib/gateway/server-client"
import { LensFilters } from "@/features/lens/lens-filters"
import { LensFiltersSkeleton } from "@/features/lens/lens-filters-skeleton"
import { lensDateRange, type LensDateRange } from "@/features/lens/search-params"
import { TracesTable } from "@/features/lens/traces/traces-table"
import { TracesTableSkeleton } from "@/features/lens/traces/traces-grid"
import { searchParamStringSchema, type SearchParamStringInput } from "@/lib/search-params"
import type { LensSubject, TraceSubject } from "@/data/types"
import { resolveWorkspace } from "@/data/workspaces"
import { zTraceId, zSpanId } from "@/lib/gateway/client/zod.gen"
import { RequestError } from "@/components/request-error"
import type { Error as GatewayError } from "@/lib/gateway/client"

export const metadata: Metadata = {
  title: "Traces",
}

const defaultTraceLimit = 25

const tracesSearchParamsSchema = z.object({
  agent_name: searchParamStringSchema,
  app_client_id: searchParamStringSchema,
  user_id: searchParamStringSchema,
  session_id: searchParamStringSchema,
  from: searchParamStringSchema,
  to: searchParamStringSchema,
  page_token: searchParamStringSchema,
  limit: searchParamStringSchema,
  trace_id: searchParamStringSchema.pipe(zTraceId.optional()),
  span_id: searchParamStringSchema.pipe(zSpanId.optional()),
  operation_id: searchParamStringSchema
    .transform((value) => (value === undefined ? undefined : Number(value)))
    .pipe(z.number().int().positive().optional()),
  section: searchParamStringSchema.pipe(
    z.enum(["input_messages", "output_messages", "tool_arguments", "tool_result"]).optional()
  ),
})

type TracesSearchParams = {
  agent_name?: SearchParamStringInput
  app_client_id?: SearchParamStringInput
  user_id?: SearchParamStringInput
  session_id?: SearchParamStringInput
  from?: SearchParamStringInput
  to?: SearchParamStringInput
  page_token?: SearchParamStringInput
  limit?: SearchParamStringInput
  trace_id?: SearchParamStringInput
  span_id?: SearchParamStringInput
  operation_id?: SearchParamStringInput
  section?: SearchParamStringInput
}

export default function TracesPage(props: {
  params: Promise<{ orgSlug: string; workspaceSlug: string }>
  searchParams: Promise<TracesSearchParams>
}) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader title="Traces" />
      <Suspense
        fallback={
          <div className="flex min-w-0 flex-1 flex-col">
            <LensFiltersSkeleton secondary />
            <EventsChartSkeleton />
            <TracesTableSkeleton copilotStudio={false} />
          </div>
        }
      >
        <Content {...props} />
      </Suspense>
    </div>
  )
}

async function Content({
  params,
  searchParams,
}: {
  params: Promise<{ orgSlug: string; workspaceSlug: string }>
  searchParams: Promise<TracesSearchParams>
}) {
  const { orgSlug, workspaceSlug } = await params
  const workspace = await resolveWorkspace(orgSlug, workspaceSlug)
  if (workspace.kind === "error")
    return <RequestError title="Could not load this workspace" error={workspace.error} />
  if (workspace.kind !== "ready") {
    return <RequestError title="Could not load traces" description="Workspace is unavailable" />
  }
  if (!workspace.workspace.capabilities.observability.read) {
    return (
      <RequestError
        title="Could not load traces"
        description="You do not have Lens access in this Workspace"
      />
    )
  }

  const resolved = resolveTracesSearchParams(searchParams)
  const workspaceId = workspace.workspace.id
  const contentKey = JSON.stringify(await resolved)
  const scope = resolved.then((params) =>
    resolvePageSelection(workspace, "lens/traces", {
      agent_name: params.agentName,
      app_client_id: params.appClientID,
      user_id: params.userID,
      session_id: params.sessionID,
    })
  )

  return (
    <div className="flex min-w-0 flex-1 flex-col">
      <Suspense fallback={<LensFiltersSkeleton secondary />}>
        <Filters searchParams={resolved} scope={scope} />
      </Suspense>
      <Suspense key={`chart:${contentKey}`} fallback={<EventsChartSkeleton />}>
        <Chart searchParams={resolved} workspaceId={workspaceId} scope={scope} />
      </Suspense>
      <Suspense
        key={`traces:${contentKey}`}
        fallback={<TracesSkeleton subject={scope.then((selection) => selection.subject)} />}
      >
        <Traces searchParams={resolved} workspaceId={workspaceId} scope={scope} />
      </Suspense>
    </div>
  )
}

async function Filters({
  searchParams,
  scope: scopePromise,
}: {
  searchParams: Promise<ResolvedTracesSearchParams>
  scope: Promise<ResolvedPageSelection>
}) {
  const params = await searchParams
  const scope = await scopePromise
  if (scope.error) {
    return (
      <>
        <RememberPageSelection {...scope} />
        <LensFilters
          workspaceId={scope.workspaceId}
          agents={scope.agents}
          apps={scope.apps}
          selectedAgentName={scope.selected.agent_name}
          selectedAppClientID={scope.selected.app_client_id}
          selectedUserID={scope.selected.user_id}
          sessions={scope.sessions}
          from={params.range.from}
          to={params.range.to}
        />
      </>
    )
  }

  return (
    <>
      <RememberRoute />
      <RememberPageSelection {...scope} />
      <LensFilters
        workspaceId={scope.workspaceId}
        defaultApp={scope.defaultApp}
        sessionNextPageToken={scope.sessionNextPageToken}
        agents={scope.agents}
        apps={scope.apps}
        selectedAppClientID={scope.selected.app_client_id}
        selectedUserID={scope.selected.user_id}
        sessions={scope.sessions}
        selectedAgentName={scope.selected.agent_name}
        selectedSessionId={scope.selected.session_id}
        from={params.range.from}
        to={params.range.to}
      />
    </>
  )
}

async function Chart({
  searchParams,
  workspaceId,
  scope: scopePromise,
}: {
  searchParams: Promise<ResolvedTracesSearchParams>
  workspaceId: string
  scope: Promise<ResolvedPageSelection>
}) {
  const params = await searchParams
  const scope = await scopePromise
  if (scope.error) {
    return null
  }
  if (params.error || params.range.error) return null

  const subject = selectedTraceSubject(scope)
  if (!subject) return null

  const result = await getTraceChart(
    subject,
    { started_after: params.range.from, started_before: params.range.to },
    { client: getGatewayServerClient(workspaceId) }
  )
  if (result.error) {
    return <RequestError title="Could not load traces" error={result.error} />
  }

  return <EventsChart data={result.data} label="Traces" />
}

async function Traces({
  searchParams,
  workspaceId,
  scope: scopePromise,
}: {
  searchParams: Promise<ResolvedTracesSearchParams>
  workspaceId: string
  scope: Promise<ResolvedPageSelection>
}) {
  const params = await searchParams
  const scope = await scopePromise
  if (params.error)
    return <RequestError resetFilters title="Invalid trace filters" error={params.error} />
  if (scope.error) return <RequestError title="Could not load trace sessions" error={scope.error} />
  if (params.range.error)
    return (
      <RequestError
        resetFilters
        title="That date range is out of reach"
        error={params.range.error}
      />
    )

  const subject = selectedTraceSubject(scope)
  if (!subject) {
    return scope.subject?.kind === "agent" ? (
      <AdministrationState
        description="Traces appear once this agent has a conversation."
        kind="empty"
        title="No conversations"
      />
    ) : (
      <AdministrationState
        description="Traces appear for agents and apps you can access in this workspace."
        kind="empty"
        title="No agents or apps"
      />
    )
  }

  if (params.traceID) {
    const result = await findTrace(subject, params.traceID, {
      client: getGatewayServerClient(workspaceId),
    })
    return (
      <TracesTable
        key={JSON.stringify([subject, params.traceID])}
        subject={subject}
        data={result.data ? { traces: [result.data], nextPageToken: "", limit: 1 } : undefined}
        error={result.error}
        range={params.range}
        workspaceId={workspaceId}
      />
    )
  }

  const result = await listTraces(
    subject,
    {
      limit: params.limit,
      page_token:
        scope.selected.app_client_id === scope.requested.app_client_id &&
        (!scope.requested.user_id || scope.selected.user_id === scope.requested.user_id) &&
        scope.selected.agent_name === scope.requested.agent_name &&
        scope.selected.session_id === scope.requested.session_id
          ? params.pageToken
          : undefined,
      started_after: params.range.from,
      started_before: params.range.to,
    },
    { client: getGatewayServerClient(workspaceId) }
  )

  return (
    <TracesTable
      key={
        subject.kind !== "agent"
          ? `app:${subject.clientID}:${subject.kind === "external-agent" ? (subject.sessionId ?? "") : (subject.userID ?? "")}`
          : `agent:${subject.name}:${subject.sessionId}`
      }
      data={result.data}
      subject={subject}
      error={result.error}
      range={params.range}
      workspaceId={workspaceId}
    />
  )
}

type ResolvedTracesSearchParams = {
  error?: GatewayError
  agentName?: string
  appClientID?: string
  userID?: string
  limit: number
  pageToken?: string
  range: LensDateRange
  sessionID?: string
  traceID?: string
}

async function resolveTracesSearchParams(searchParams: Promise<TracesSearchParams>) {
  const parsed = tracesSearchParamsSchema.safeParse(await searchParams)
  const params = parsed.success ? parsed.data : tracesSearchParamsSchema.parse({})

  return {
    error: parsed.success
      ? undefined
      : {
          code: "invalid_request",
          message: "Check the trace, span, and operation IDs in this link.",
        },
    agentName: params.agent_name,
    appClientID: params.app_client_id,
    userID: params.user_id,
    limit: parseLimitParam(params.limit),
    pageToken: params.page_token,
    range: lensDateRange(params.from, params.to),
    sessionID: params.session_id,
    traceID: params.trace_id,
  } satisfies ResolvedTracesSearchParams
}

function parseLimitParam(value?: string) {
  const limit = Number(value)
  return Number.isInteger(limit) && limit >= 1 && limit <= 100 ? limit : defaultTraceLimit
}

async function TracesSkeleton({ subject }: { subject: Promise<LensSubject | undefined> }) {
  const selected = await subject
  return (
    <TracesTableSkeleton
      copilotStudio={
        selected?.kind === "external-agent" && selected.providerKind === "microsoft-copilot-studio"
      }
    />
  )
}

function selectedTraceSubject(scope: ResolvedPageSelection): TraceSubject | undefined {
  const subject = scope.subject
  if (!subject) return
  if (subject.kind !== "agent") return subject
  const sessionId = scope.selected.session_id
  if (!sessionId) return
  return { ...subject, sessionId }
}
