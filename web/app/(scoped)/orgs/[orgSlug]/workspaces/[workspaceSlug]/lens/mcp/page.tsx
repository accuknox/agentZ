import { RememberRoute } from "@/data/route-memory"
import { RequestError } from "@/components/request-error"
import type { Metadata } from "next"
import { Suspense } from "react"
import * as z from "zod"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { resolvePageSelection, type ResolvedPageSelection } from "@/data/page-selection"
import { RememberPageSelection } from "@/components/page-selection"
import { readMcpGraph } from "@/features/lens/queries"
import { getGatewayServerClient } from "@/lib/gateway/server-client"
import { McpEmptyState, McpGraph } from "@/features/lens/mcp/mcp-graph"
import { McpGraphSkeleton } from "@/features/lens/mcp/mcp-graph-skeleton"
import { LensFilters } from "@/features/lens/lens-filters"
import { LensFiltersSkeleton } from "@/features/lens/lens-filters-skeleton"
import { lensDateRange } from "@/features/lens/search-params"
import { searchParamStringSchema, type SearchParamStringInput } from "@/lib/search-params"
import { resolveWorkspace } from "@/data/workspaces"
import type { WorkspaceType } from "@/lib/gateway/client"

export const metadata: Metadata = {
  title: "MCP Observability",
}

const mcpSearchParamsSchema = z.object({
  agent_name: searchParamStringSchema,
  app_client_id: searchParamStringSchema,
  user_id: searchParamStringSchema,
  session_id: searchParamStringSchema,
  from: searchParamStringSchema,
  to: searchParamStringSchema,
})

type McpSearchParams = {
  agent_name?: SearchParamStringInput
  app_client_id?: SearchParamStringInput
  user_id?: SearchParamStringInput
  session_id?: SearchParamStringInput
  from?: SearchParamStringInput
  to?: SearchParamStringInput
}

/**
 * McpPage renders MCP observability for one selected agent and date range.
 */
export default function McpPage(props: {
  params: Promise<{ orgSlug: string; workspaceSlug: string }>
  searchParams: Promise<McpSearchParams>
}) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader title="MCP Observability" />
      <Suspense
        fallback={
          <div className="flex min-w-0 flex-1 flex-col">
            <LensFiltersSkeleton secondary />
            <McpGraphSkeleton />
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
  searchParams: Promise<McpSearchParams>
}) {
  const { orgSlug, workspaceSlug } = await params
  const workspace = await resolveWorkspace(orgSlug, workspaceSlug)
  if (workspace.kind === "error")
    return <RequestError title="Could not load this workspace" error={workspace.error} />
  if (workspace.kind !== "ready") {
    return (
      <RequestError title="Could not load MCP activity" description="Workspace is unavailable" />
    )
  }
  if (!workspace.workspace.capabilities.observability.read) {
    return (
      <RequestError
        title="Could not load MCP activity"
        description="You do not have Lens access in this Workspace"
      />
    )
  }

  const resolved = resolveMcpSearchParams(searchParams)
  const workspaceId = workspace.workspace.id
  const contentKey = JSON.stringify(await resolved)
  const selection = resolved.then((params) =>
    resolvePageSelection(workspace, "lens/mcp", {
      agent_name: params.agentName,
      app_client_id: params.appClientID,
      user_id: params.userID,
      session_id: params.sessionID,
    })
  )

  return (
    <div className="flex min-w-0 flex-1 flex-col">
      <Suspense fallback={<LensFiltersSkeleton secondary />}>
        <Filters searchParams={resolved} selection={selection} />
      </Suspense>
      <Suspense key={contentKey} fallback={<McpGraphSkeleton />}>
        <Graph
          searchParams={resolved}
          workspaceId={workspaceId}
          workspaceType={workspace.workspace.type}
          selection={selection}
        />
      </Suspense>
    </div>
  )
}

async function Filters({
  searchParams,
  selection,
}: {
  searchParams: Promise<ResolvedMcpSearchParams>
  selection: Promise<ResolvedPageSelection>
}) {
  const [{ range }, scope] = await Promise.all([searchParams, selection])
  return (
    <>
      {!scope.error ? <RememberRoute /> : null}
      <RememberPageSelection {...scope} />
      <LensFilters
        workspaceId={scope.workspaceId}
        defaultApp={scope.defaultApp}
        sessions={scope.sessions}
        selectedSessionId={scope.selected.session_id}
        sessionNextPageToken={scope.sessionNextPageToken}
        agents={scope.agents}
        apps={scope.apps}
        selectedAppClientID={scope.selected.app_client_id}
        selectedUserID={scope.selected.user_id}
        selectedAgentName={scope.selected.agent_name}
        from={range.from}
        to={range.to}
      />
    </>
  )
}

async function Graph({
  searchParams,
  workspaceId,
  workspaceType,
  selection,
}: {
  searchParams: Promise<ResolvedMcpSearchParams>
  workspaceId: string
  workspaceType: WorkspaceType
  selection: Promise<ResolvedPageSelection>
}) {
  const params = await searchParams
  const range = params.range
  const scope = await selection

  if (scope.error) {
    return (
      <>
        <RememberPageSelection {...scope} />
        <RequestError title="Could not load MCP activity" error={scope.error} />
      </>
    )
  }

  if (!scope.subject) {
    return (
      <AdministrationState
        description="MCP activity appears for agents and apps you can access in this workspace."
        kind="empty"
        title="No agents or apps"
      />
    )
  }
  if (range.error)
    return <RequestError resetFilters title="That date range is out of reach" error={range.error} />

  if (workspaceType === "coding" && scope.subject.kind === "agent" && !scope.selected.session_id) {
    return (
      <AdministrationState
        description="MCP activity appears once this agent has a conversation."
        kind="empty"
        title="No conversations"
      />
    )
  }

  const result = await readMcpGraph(
    scope.subject,
    { from: range.from, to: range.to, session_id: scope.selected.session_id },
    { client: getGatewayServerClient(workspaceId) }
  )
  if (result.error) {
    return <RequestError title="Could not load MCP activity" error={result.error} />
  }

  if (result.data.connections.length === 0) {
    return <McpEmptyState subjectName={scope.subject.name} />
  }

  return (
    <section className="flex min-h-0 min-w-0 flex-1">
      <McpGraph
        workspaceId={workspaceId}
        subject={scope.subject}
        key={[
          scope.subject.kind !== "agent"
            ? `app:${scope.subject.clientID}`
            : `agent:${scope.subject.name}`,
          scope.selected.session_id,
          range.from,
          range.to,
          result.data.connections.length,
          result.data.tools.length,
          result.data.edges.length,
        ].join(":")}
        graph={result.data}
      />
    </section>
  )
}

type ResolvedMcpSearchParams = {
  agentName?: string
  appClientID?: string
  userID?: string
  sessionID?: string
  range: ReturnType<typeof lensDateRange>
}

async function resolveMcpSearchParams(
  searchParams: Promise<McpSearchParams>
): Promise<ResolvedMcpSearchParams> {
  const params = mcpSearchParamsSchema.parse(await searchParams)

  return {
    agentName: params.agent_name,
    appClientID: params.app_client_id,
    userID: params.user_id,
    sessionID: params.session_id,
    range: lensDateRange(params.from, params.to),
  }
}
