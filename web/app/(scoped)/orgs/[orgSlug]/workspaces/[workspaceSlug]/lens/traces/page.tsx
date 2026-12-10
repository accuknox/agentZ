import { RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { Suspense } from "react"
import * as z from "zod"
import { AdministrationPageHeader } from "@/components/administration"
import { EventsChart } from "@/components/events-chart"
import { EventsChartSkeleton } from "@/components/events-chart-skeleton"
import { Skeleton } from "@/components/ui/skeleton"
import { resolvePageSelection, type ResolvedPageSelection } from "@/data/page-selection"
import { RememberPageSelection } from "@/components/page-selection"
import { findTraceAction, getTraceChartAction, listTracesAction } from "@/data/lens.actions"
import { LensFilters } from "@/app/(scoped)/orgs/[orgSlug]/workspaces/[workspaceSlug]/lens/lens-filters"
import {
  lensDateRange,
  type LensDateRange,
} from "@/app/(scoped)/orgs/[orgSlug]/workspaces/[workspaceSlug]/lens/search-params"
import { TracesSkeleton } from "@/app/(scoped)/orgs/[orgSlug]/workspaces/[workspaceSlug]/lens/traces/traces-skeleton"
import { TracesTable } from "@/app/(scoped)/orgs/[orgSlug]/workspaces/[workspaceSlug]/lens/traces/traces-table"
import { searchParamStringSchema, type SearchParamStringInput } from "@/lib/search-params"
import type { TraceSubject } from "@/data/types"
import { getWorkspaceScope } from "@/data/workspaces"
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

export default async function TracesPage({
  params,
  searchParams,
}: {
  params: Promise<{ orgSlug: string; workspaceSlug: string }>
  searchParams: Promise<TracesSearchParams>
}) {
  const { orgSlug, workspaceSlug } = await params
  const workspace = await getWorkspaceScope(orgSlug, workspaceSlug)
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
    <main className="flex min-w-0 flex-1 flex-col gap-6 p-0">
      <AdministrationPageHeader title="Traces" />
      <div className="flex min-w-0 flex-1 flex-col gap-0">
        <Suspense
          fallback={
            <div className="flex flex-col gap-2 border-b px-4 py-2 sm:flex-row sm:px-6">
              <Skeleton className="h-8 w-full sm:w-64" />
              <Skeleton className="h-8 w-full sm:w-72" />
              <Skeleton className="h-8 w-full sm:w-72" />
            </div>
          }
        >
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
    </main>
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

  const result = await getTraceChartAction(
    subject,
    {
      started_after: params.range.from,
      started_before: params.range.to,
    },
    workspaceId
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
    const message =
      scope.subject?.kind === "agent"
        ? "No trace sessions for this agent"
        : "No accessible agents or apps"
    return <EmptyState message={message} />
  }

  if (params.traceID) {
    const result = await findTraceAction(subject, params.traceID, workspaceId)
    return (
      <TracesTable
        key={JSON.stringify([subject, params.traceID])}
        subject={subject}
        data={
          result.data
            ? { traces: [result.data], nextPageToken: "", hasNextPage: false, limit: 1 }
            : undefined
        }
        error={result.error}
        range={params.range}
        workspaceId={workspaceId}
      />
    )
  }

  const result = await listTracesAction(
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
    workspaceId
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

function EmptyState({ message }: { message: string }) {
  return (
    <div className="flex h-48 items-center justify-center text-sm text-muted-foreground">
      {message}
    </div>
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
