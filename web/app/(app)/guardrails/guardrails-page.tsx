import { Suspense, type ReactNode } from "react"
import { EventsChart } from "@/components/events-chart"
import { EventsChartSkeleton } from "@/components/events-chart-skeleton"
import { dayjs } from "@/lib/format"
import { notFound, redirect } from "next/navigation"
import { z } from "zod"
import { AdministrationState } from "@/components/administration"
import { Skeleton } from "@/components/ui/skeleton"
import {
  listGuardrailConnectionsQuery,
  listGuardrailPoliciesQuery,
  getGuardrailSettingsQuery,
  listGuardrailEventSourcesQuery,
} from "@/data/guardrail.queries"
import { getWorkspaceDirectory } from "@/data/workspaces"
import {
  getGuardrailEventChart,
  listGuardrailEvents,
  type GuardrailEventSources,
  type ResourceCapabilities,
} from "@/lib/gateway/client"
import { getGatewayServerClient } from "@/lib/gateway/server-client"
import { zGuardrailRuntimeEvaluation } from "@/lib/gateway/client/zod.gen"
import {
  GuardrailPolicyList,
  GuardrailConnectionList,
  GuardrailRolloutRefresh,
} from "./resource-list"
import { PolicyEditor } from "./policy-editor"
import { GuardrailOrganizationSettings } from "./settings"
import { GuardrailEvents } from "./events"
import { GuardrailEventFilters } from "./event-filters"
import { RequestError } from "@/components/request-error"

const eventSearchSchema = z.object({
  action: zGuardrailRuntimeEvaluation.shape.action.optional(),
  phase: zGuardrailRuntimeEvaluation.shape.phase.optional(),
  trace_id: z.string().optional(),
  session_id: z.string().optional(),
  workspace_id: z.string().optional(),
  agent_name: z.string().optional(),
  client_id: z.string().optional(),
  cursor: z.string().optional(),
  from: z.iso.datetime({ offset: true }).optional(),
  to: z.iso.datetime({ offset: true }).optional(),
})

type GuardrailsPageProps = {
  orgSlug: string
  basePath: `/orgs/${string}/guardrails`
  canAdminister: boolean
  connectionCapabilities: ResourceCapabilities
  eventCapabilities: ResourceCapabilities
  policyCapabilities: ResourceCapabilities
  view: string[]
  searchParams: Record<string, string | string[] | undefined>
  workspaceId?: string
}

export function GuardrailsPage(props: GuardrailsPageProps) {
  const {
    basePath,
    canAdminister,
    connectionCapabilities,
    eventCapabilities,
    policyCapabilities,
    view,
    searchParams,
    workspaceId,
    orgSlug,
  } = props

  let defaultSection = "events"
  if (connectionCapabilities.read) defaultSection = "providers"
  if (policyCapabilities.read) defaultSection = "policies"
  const section = view[0] ?? defaultSection
  if (!["policies", "providers", "events", "settings"].includes(section) || view.length > 2)
    notFound()
  if (section !== "policies" && section !== "events" && view.length > 1) notFound()
  const scope = { workspaceId }

  if (section === "events") {
    if (!eventCapabilities.read) return <AdministrationState kind="forbidden" />
    if (view[1]) redirect(`${basePath}/events?event=${encodeURIComponent(view[1])}`)
    const input = eventSearchSchema.safeParse(searchParams)
    if (!input.success)
      return (
        <RequestError
          resetFilters
          title="Invalid event filters"
          description="Check the selected time range and filters."
        />
      )
    return (
      <Suspense
        fallback={
          <div className="flex min-w-0 flex-col">
            <div className="flex min-h-12 flex-wrap items-center gap-1.5 border-b px-4 py-2 md:px-6">
              {workspaceId ? null : <Skeleton className="h-8 w-full sm:w-48" />}
              <Skeleton className="h-8 w-full sm:w-64" />
              <Skeleton className="h-7 w-42" />
              <Skeleton className="h-7 w-21.5" />
            </div>
            <EventsChartSkeleton />
            <GuardrailEvents basePath={basePath} workspaceId={workspaceId} />
          </div>
        }
      >
        <GuardrailEventsSection
          basePath={basePath}
          filters={input.data}
          orgSlug={orgSlug}
          workspaceId={workspaceId}
        />
      </Suspense>
    )
  }

  const canRead = section === "providers" ? connectionCapabilities.read : policyCapabilities.read
  if (!canRead) return <AdministrationState kind="forbidden" />
  if (section === "settings" && (workspaceId || !canAdminister))
    return <AdministrationState kind="forbidden" />
  if (section === "policies" && view[1] === "new" && !policyCapabilities.create)
    return <AdministrationState kind="forbidden" />
  let fallback = (
    <GuardrailPolicyList
      canCreate={policyCapabilities.create}
      canCreateConnection={connectionCapabilities.create}
      scope={scope}
    />
  )
  if (section === "providers")
    fallback = <GuardrailConnectionList canCreate={connectionCapabilities.create} scope={scope} />
  if (section === "settings")
    fallback = (
      <div
        aria-label="Loading settings"
        className="flex max-w-4xl min-w-0 flex-col gap-5 px-4 md:px-6"
        role="status"
      >
        <Skeleton className="h-5 w-44" />
        <Skeleton className="h-4 w-full max-w-xl" />
        <Skeleton className="h-8 w-full" />
      </div>
    )
  return (
    <Suspense fallback={fallback}>
      <GuardrailResources {...props} section={section} />
    </Suspense>
  )
}

async function GuardrailEventsSection({
  basePath,
  filters: { cursor, ...filters },
  orgSlug,
  workspaceId,
}: {
  basePath: GuardrailsPageProps["basePath"]
  filters: z.infer<typeof eventSearchSchema>
  orgSlug: string
  workspaceId?: string
}) {
  const client = getGatewayServerClient(workspaceId)
  const headers = workspaceId ? { "X-AgentZ-Workspace-ID": workspaceId } : undefined
  const to = filters.to ?? dayjs().toISOString()
  const from = filters.from ?? dayjs(to).subtract(24, "hour").toISOString()
  const query = { ...filters, from, to }
  const chart = getGuardrailEventChart({ client, headers, query })
  const page = listGuardrailEvents({ client, headers, query: { ...query, limit: 25, cursor } })
  const [directory, sources] = await Promise.all([
    getWorkspaceDirectory(orgSlug),
    listGuardrailEventSourcesQuery(workspaceId ?? filters.workspace_id),
  ])
  const workspaces =
    directory.directory?.workspaces.filter((item) => item.capabilities.guardrail_events.read) ?? []
  return (
    <div className="flex min-w-0 flex-col">
      <GuardrailEventFilters
        {...query}
        sources={sources.data ?? { agents: [], apps: [] }}
        workspaces={workspaces}
        scopedWorkspaceId={workspaceId}
      />
      {sources.error ? (
        <RequestError
          compact
          className="px-6 py-3"
          title="Could not load event sources"
          error={sources.error}
        />
      ) : null}
      <Suspense key={`chart:${JSON.stringify(query)}`} fallback={<EventsChartSkeleton />}>
        <GuardrailChart result={chart} />
      </Suspense>
      <Suspense
        key={`events:${JSON.stringify({ ...query, cursor })}`}
        fallback={<GuardrailEvents basePath={basePath} workspaceId={workspaceId} />}
      >
        <GuardrailEventList
          result={page}
          apps={sources.data?.apps ?? []}
          basePath={basePath}
          workspaceId={workspaceId}
        />
      </Suspense>
    </div>
  )
}

async function GuardrailResources({
  connectionCapabilities,
  policyCapabilities,
  basePath,
  searchParams,
  section,
  view,
  workspaceId,
}: GuardrailsPageProps & { section: string }) {
  const scope = { workspaceId }
  const needsConnections =
    connectionCapabilities.read && (section === "providers" || section === "policies")
  const needsPolicies = section !== "providers"
  const needsSettings =
    section === "settings" ||
    (workspaceId !== undefined && section === "policies" && view[1] === undefined)
  const [connectionResult, policyResult, settingsResult] = await Promise.all([
    needsConnections ? listGuardrailConnectionsQuery(workspaceId) : Promise.resolve(undefined),
    needsPolicies ? listGuardrailPoliciesQuery(workspaceId) : Promise.resolve(undefined),
    needsSettings ? getGuardrailSettingsQuery(workspaceId) : Promise.resolve(undefined),
  ])
  const error = connectionResult?.error ?? policyResult?.error ?? settingsResult?.error
  if (error) return <RequestError title="Could not load guardrails" error={error} />
  const connections = connectionResult?.data?.items ?? []
  const policies = policyResult?.data?.items ?? []
  const settings = settingsResult?.data
  let content: ReactNode = (
    <GuardrailConnectionList
      canCreate={connectionCapabilities.create}
      connections={connections}
      scope={scope}
    />
  )
  if (section === "policies") {
    content = (
      <GuardrailPolicyList
        canCreate={policyCapabilities.create}
        canCreateConnection={connectionCapabilities.create}
        page={{ connections, policies }}
        scope={scope}
      />
    )
    if (view[1]) {
      const selectedScope = searchParams.scope
      const policy = policies.find(
        (item) => item.name === view[1] && (!selectedScope || item.scope === selectedScope)
      )
      if (view[1] !== "new" && !policy) notFound()
      content = (
        <>
          {content}
          <PolicyEditor
            basePath={basePath}
            canCreateConnection={connectionCapabilities.create}
            connections={connections}
            key={`${view[1]}/${policy?.scope ?? "new"}`}
            policy={policy}
            scope={scope}
          />
        </>
      )
    }
  }
  if (section === "settings" && settings)
    content = <GuardrailOrganizationSettings initial={settings} policies={policies} />

  return (
    <>
      {workspaceId && settings && settings.mandatoryPolicies.length > 0 ? (
        <div className="px-4 md:px-6">
          <div className="flex items-center gap-2 text-sm text-muted-foreground">
            <span>
              {settings.mandatoryPolicies.length} required organization{" "}
              {settings.mandatoryPolicies.length === 1
                ? "policy applies automatically."
                : "policies apply automatically."}
            </span>
          </div>
        </div>
      ) : null}
      <GuardrailRolloutRefresh
        pending={
          connections.some((item) => item.status.state === "Pending") ||
          policies.some((item) => item.status.state === "Pending")
        }
      />
      {content}
    </>
  )
}

async function GuardrailChart({
  result,
}: {
  result: ReturnType<typeof getGuardrailEventChart<false>>
}) {
  const response = await result
  if (response.error)
    return (
      <AdministrationState
        kind="failed"
        title="Could not load activity"
        description={response.error.message}
      />
    )
  return (
    <EventsChart
      label="Interventions"
      data={{
        total: response.data.total,
        points: response.data.points.map((point) => ({
          label: dayjs(point.time).format("MMM D, h:mm A"),
          count: point.count,
        })),
      }}
    />
  )
}

async function GuardrailEventList({
  result,
  apps,
  basePath,
  workspaceId,
}: {
  result: ReturnType<typeof listGuardrailEvents<false>>
  apps: GuardrailEventSources["apps"]
  basePath: `/orgs/${string}/guardrails`
  workspaceId?: string
}) {
  const response = await result
  if (response.error)
    return (
      <AdministrationState
        kind="failed"
        title="Could not load guardrail events"
        description={response.error.message}
      />
    )
  return (
    <GuardrailEvents
      basePath={basePath}
      page={{ apps, data: response.data }}
      workspaceId={workspaceId}
    />
  )
}
