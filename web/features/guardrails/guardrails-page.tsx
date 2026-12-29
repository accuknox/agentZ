import { Suspense, type ReactNode } from "react"
import { connection } from "next/server"
import { EventsChart } from "@/components/events-chart"
import { EventsChartSkeleton } from "@/components/events-chart-skeleton"
import { dayjs } from "@/lib/format"
import { notFound } from "next/navigation"
import { z } from "zod"
import { AdministrationState } from "@/components/administration"
import { GuardrailSheetSkeleton } from "./guardrail-sheet-skeleton"
import {
  GuardrailEventFiltersSkeleton,
  GuardrailEventsSkeleton,
  GuardrailSettingsSkeleton,
} from "./guardrails-skeleton"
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
  type ResourceCapabilities,
} from "@/lib/gateway/client"
import { serverCall } from "@/data/gateway"
import type { ResourceCluster } from "@/data/resource-target"
import { ClusterSelect } from "@/components/cluster-select"
import { ConfirmedSummaries } from "@/components/cluster-features"
import { zGuardrailRuntimeEvaluation } from "@/lib/gateway/client/zod.gen"
import {
  GuardrailPolicyList,
  GuardrailConnectionList,
  GuardrailRolloutRefresh,
  PolicyEditor,
} from "./resource-list"
import { pendingKeys } from "./pending"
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

type ResourceProps = {
  basePath: `/orgs/${string}/guardrails`
  connectionCapabilities: ResourceCapabilities
  policyCapabilities: ResourceCapabilities
  view: string[]
  searchParams: Record<string, string | string[] | undefined>
  organizationId: string
  workspaceId?: string
  /** The customer cluster that holds these resources. Unset for Hosted. */
  cluster?: ResourceCluster
}

type GuardrailsPageProps = ResourceProps & {
  orgSlug: string
  canAdminister: boolean
  /** The clusters an organization page can switch between. */
  clusters?: ResourceCluster[]
  eventCapabilities: ResourceCapabilities
}

export function GuardrailsPage({
  orgSlug,
  canAdminister,
  clusters = [],
  eventCapabilities,
  ...props
}: GuardrailsPageProps) {
  const { basePath, connectionCapabilities, policyCapabilities, view, searchParams, workspaceId } =
    props

  let defaultSection = "events"
  if (connectionCapabilities.read) defaultSection = "providers"
  if (policyCapabilities.read) defaultSection = "policies"
  const section = view[0] ?? defaultSection
  if (!["policies", "providers", "events", "settings"].includes(section) || view.length > 2)
    notFound()
  if (section !== "policies" && view.length > 1) notFound()
  const scope = guardrailScope(props)

  if (section === "events") {
    if (!eventCapabilities.read) return <AdministrationState kind="forbidden" />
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
        fallback={<GuardrailEventsSkeleton basePath={basePath} workspaceId={workspaceId} />}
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
  if (section === "policies" && view[1])
    fallback = (
      <>
        {fallback}
        <GuardrailSheetSkeleton policy editing={view[1] !== "new"} basePath={basePath} />
      </>
    )
  if (section === "providers")
    fallback = <GuardrailConnectionList canCreate={connectionCapabilities.create} scope={scope} />
  if (section === "settings") fallback = <GuardrailSettingsSkeleton />
  // The baseline exists only on Hosted, so its settings have no cluster to choose.
  const target = section === "settings" ? { ...props, cluster: undefined } : props
  return (
    <>
      {clusters.length > 0 && section !== "settings" ? (
        <div className="flex justify-end px-4 md:px-6">
          <ClusterSelect clusters={clusters} value={props.cluster?.id} />
        </div>
      ) : null}
      <Suspense key={target.cluster?.id} fallback={fallback}>
        <GuardrailResources {...target} section={section} />
      </Suspense>
    </>
  )
}

function guardrailScope({ cluster, organizationId, workspaceId }: ResourceProps) {
  return {
    organizationId,
    workspaceId,
    installationId: workspaceId ? undefined : cluster?.id,
    cluster,
  }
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
  if (!filters.from || !filters.to) await connection()
  const call = serverCall(workspaceId)
  const to = filters.to ?? dayjs().toISOString()
  const from = filters.from ?? dayjs(to).subtract(24, "hour").toISOString()
  const query = { ...filters, from, to }
  const chart = getGuardrailEventChart({ ...call, query })
  const page = listGuardrailEvents({ ...call, query: { ...query, limit: 25, cursor } })
  const sources = listGuardrailEventSourcesQuery(workspaceId ?? filters.workspace_id)
  return (
    <div className="flex min-w-0 flex-col">
      <Suspense fallback={<GuardrailEventFiltersSkeleton workspace={!!workspaceId} />}>
        <EventFilters query={query} orgSlug={orgSlug} workspaceId={workspaceId} sources={sources} />
      </Suspense>
      <Suspense key={`chart:${JSON.stringify(query)}`} fallback={<EventsChartSkeleton />}>
        <GuardrailChart result={chart} />
      </Suspense>
      <Suspense
        key={`events:${JSON.stringify({ ...query, cursor })}`}
        fallback={<GuardrailEvents basePath={basePath} workspaceId={workspaceId} />}
      >
        <GuardrailEventList
          result={page}
          sources={sources}
          basePath={basePath}
          workspaceId={workspaceId}
        />
      </Suspense>
    </div>
  )
}

async function GuardrailResources(props: ResourceProps & { section: string }) {
  const {
    connectionCapabilities,
    policyCapabilities,
    basePath,
    searchParams,
    section,
    view,
    workspaceId,
  } = props
  const scope = guardrailScope(props)
  const clusterName = props.cluster?.name
  const needsConnections =
    connectionCapabilities.read && (section === "providers" || section === "policies")
  const needsPolicies = section !== "providers"
  const needsSettings =
    section === "settings" ||
    (workspaceId !== undefined && section === "policies" && view[1] === undefined)
  const [connectionResult, policyResult, settingsResult] = await Promise.all([
    needsConnections ? listGuardrailConnectionsQuery(scope) : Promise.resolve(undefined),
    needsPolicies ? listGuardrailPoliciesQuery(scope) : Promise.resolve(undefined),
    needsSettings ? getGuardrailSettingsQuery(workspaceId) : Promise.resolve(undefined),
  ])
  const error = connectionResult?.error ?? policyResult?.error ?? settingsResult?.error
  if (error) return <RequestError title="Could not load guardrails" error={error} />
  const summaries =
    section === "providers" ? connectionResult?.data?.summaries : policyResult?.data?.summaries
  if (clusterName !== undefined && summaries)
    return (
      <ConfirmedSummaries
        className="px-4 md:px-6"
        feature="Guardrails"
        note="It keeps enforcing its own policies. This is the status it last confirmed."
        reason={`${clusterName} cannot be reached.`}
        summaries={summaries}
      />
    )
  const connections = connectionResult?.data?.items ?? []
  // Policies can only use providers that the cluster has saved.
  const savedConnections = connections.filter((item) => item.revision)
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
        page={{ connections: savedConnections, policies }}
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
            connections={savedConnections}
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
      {clusterName === undefined || section === "settings" ? null : (
        <p className="px-4 text-sm text-muted-foreground md:px-6">
          {clusterName} enforces the policies assigned to its sandboxes. The organization baseline
          applies only to hosted workspaces.
        </p>
      )}
      <GuardrailRolloutRefresh
        pendingConnections={pendingKeys(connections)}
        pendingPolicies={pendingKeys(policies)}
        scope={scope}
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
  sources,
  basePath,
  workspaceId,
}: {
  result: ReturnType<typeof listGuardrailEvents<false>>
  sources: ReturnType<typeof listGuardrailEventSourcesQuery>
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
      page={{ apps: (await sources).data?.apps ?? [], data: response.data }}
      workspaceId={workspaceId}
    />
  )
}

async function EventFilters({
  query,
  orgSlug,
  workspaceId,
  sources: sourceResult,
}: {
  query: Omit<z.infer<typeof eventSearchSchema>, "cursor"> & { from: string; to: string }
  orgSlug: string
  workspaceId?: string
  sources: ReturnType<typeof listGuardrailEventSourcesQuery>
}) {
  const [directory, sources] = await Promise.all([getWorkspaceDirectory(orgSlug), sourceResult])
  const workspaces =
    directory.directory?.workspaces.filter((item) => item.capabilities.guardrail_events.read) ?? []
  return (
    <>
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
    </>
  )
}
