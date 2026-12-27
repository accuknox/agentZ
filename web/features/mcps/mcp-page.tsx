import { RequestError } from "@/components/request-error"
import { Suspense, type ComponentProps } from "react"
import * as z from "zod"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
  type AdministrationPageScope,
} from "@/components/administration"
import { Plus } from "lucide-react"
import { UnsupportedReason } from "@/components/cluster-features"
import { Button } from "@/components/ui/button"
import {
  cancelMcpCredentialAction,
  deleteScopedMcpFormAction,
  prepareMcpAction,
  prepareMcpReplacementAction,
  submitMcpAction,
  submitMcpReplacementAction,
  submitScopedMcpFormAction,
} from "@/features/mcps/actions"
import { serverCall } from "@/data/gateway"
import { Status, statuses } from "@/components/status"
import { RelativeDateTime } from "@/components/ui/table"
import { listMcpConnections, type ListMcpConnectionsData } from "@/lib/gateway/client"
import type { McpSealing } from "./sealing"
import { searchParamStringSchema, type SearchParamStringInput } from "@/lib/search-params"
import { McpTable, McpTableSkeleton } from "./mcp-table"
import { mcpOAuthCallbackURL } from "@/lib/mcp-oauth-callback-url"
import { NewMcpButton } from "./new-mcp-button"
import { resourceLabels } from "@/lib/resource-labels"
import { ScopedResourcePage, type ScopeParams } from "@/components/scoped-resource-page"
import { RememberRoute } from "@/data/route-memory"
import { ClusterSelect } from "@/components/cluster-select"
import type { ResourceCluster } from "@/data/resource-target"
import type { GatewayScope } from "@/lib/gateway/call"
import { TokenTablePagination } from "@/components/table-pagination"

const searchSchema = z.object({
  page_token: searchParamStringSchema,
  sort_by: searchParamStringSchema.pipe(z.enum(["name", "created_at"]).default("created_at")),
  sort_order: searchParamStringSchema.pipe(z.enum(["asc", "desc"]).default("desc")),
})

type SearchParams = {
  page_token?: SearchParamStringInput
  sort_by?: SearchParamStringInput
  sort_order?: SearchParamStringInput
}

export function McpRoute({
  params,
  searchParams,
  workspace = false,
}: {
  params: ScopeParams
  searchParams: Promise<SearchParams>
  workspace?: boolean
}) {
  return (
    <ScopedResourcePage
      params={params}
      fallback={
        <div className="flex min-w-0 flex-1 flex-col gap-6">
          <AdministrationPageHeaderSkeleton
            actions={
              <Button disabled>
                <Plus data-icon="inline-start" />
                {resourceLabels.mcp.action}
              </Button>
            }
            scope
            title={resourceLabels.mcp.collection}
          />
          <McpTableSkeleton workspace={workspace} />
        </div>
      }
      resource="mcp_connections"
      searchParams={searchParams}
      title={resourceLabels.mcp.collection}
    >
      {(scope) => (
        <>
          <RememberRoute />
          <McpPage
            canCreate={scope.capabilities.create}
            cluster={scope.cluster}
            clusters={scope.clusters}
            organizationId={scope.organizationId}
            pageScope={scope.pageScope}
            searchParams={searchParams}
            workspaceId={scope.workspaceId}
          />
        </>
      )}
    </ScopedResourcePage>
  )
}

async function McpPage({
  canCreate,
  cluster,
  clusters,
  organizationId,
  pageScope,
  searchParams,
  workspaceId,
}: {
  canCreate: boolean
  cluster?: ResourceCluster
  clusters: ResourceCluster[]
  organizationId: string
  pageScope: AdministrationPageScope
  searchParams: Promise<SearchParams>
  workspaceId?: string
}) {
  const installationId = workspaceId ? undefined : cluster?.id
  const scope: GatewayScope = { installationId, organizationId, workspaceId }
  const sealing: McpSealing | undefined = cluster && {
    cancelAction: cancelMcpCredentialAction.bind(null, scope),
    clusterName: cluster.name,
    installationId: cluster.id,
    prepareAction: prepareMcpAction.bind(null, scope),
    prepareReplacementAction: prepareMcpReplacementAction.bind(null, scope),
    submitAction: submitMcpAction.bind(null, scope),
    submitReplacementAction: submitMcpReplacementAction.bind(null, scope),
  }
  const createAction = canCreate ? (
    <NewMcpButton
      scope={scope}
      sealing={sealing}
      oauthCallbackURL={mcpOAuthCallbackURL()}
      submitMcpAction={submitScopedMcpFormAction.bind(null, scope)}
    />
  ) : undefined
  const table = {
    canCreate,
    deleteMcpAction: deleteScopedMcpFormAction.bind(null, scope),
    sealing,
    ...scope,
  }
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader
        actions={
          <>
            {clusters.length ? <ClusterSelect clusters={clusters} value={installationId} /> : null}
            {createAction}
          </>
        }
        scope={pageScope}
        title={resourceLabels.mcp.collection}
      />
      <Suspense key={installationId} fallback={<McpTable {...table} />}>
        <Connections searchParams={searchParams} table={table} />
      </Suspense>
    </div>
  )
}

async function Connections({
  searchParams,
  table,
}: {
  searchParams: Promise<SearchParams>
  table: Omit<ComponentProps<typeof McpTable>, "page" | "sort">
}) {
  const parsed = searchSchema.safeParse(await searchParams)
  if (!parsed.success)
    return (
      <RequestError
        resetFilters
        title="Invalid connection sorting"
        description="Choose a supported sort field and order."
      />
    )
  const { page_token, sort_by, sort_order } = parsed.data
  const sorted = { ...table, sort: { by: sort_by, order: sort_order } }
  return (
    <Suspense fallback={<McpTable {...sorted} />}>
      <ConnectionRows query={{ limit: 50, page_token, sort_by, sort_order }} table={sorted} />
    </Suspense>
  )
}

async function ConnectionRows({
  query,
  table,
}: {
  query: ListMcpConnectionsData["query"]
  table: Omit<ComponentProps<typeof McpTable>, "page">
}) {
  const { data, error } = await listMcpConnections({
    ...serverCall(table.workspaceId, table.organizationId, table.installationId),
    query: { ...query, allow_summary: true },
  })
  if (error) return <RequestError title="Could not load MCP connections" error={error} />
  const page = { mcpConnections: data.mcp_connections, nextPageToken: data.next_page_token }
  const { summaries } = data
  // The table keeps its place, so an open connection survives a disconnect.
  return (
    <>
      {summaries ? (
        <section className="flex flex-col gap-4">
          <p className="text-sm text-muted-foreground">
            <UnsupportedReason feature="MCPConnections">
              {table.sealing?.clusterName} is disconnected.
            </UnsupportedReason>{" "}
            Showing the last confirmed status of each connection.
          </p>
          <ul className="divide-y">
            {summaries.map((item) => (
              <li key={item.name} className="flex items-center gap-4 py-3 text-sm">
                <span className="flex-1 font-medium">{item.name}</span>
                <Status {...statuses.mcp[item.state]} />
                <RelativeDateTime value={item.confirmed_at} />
              </li>
            ))}
          </ul>
        </section>
      ) : null}
      {!summaries || page.mcpConnections.length > 0 ? (
        <McpTable {...table} live={!summaries} page={page} />
      ) : null}
      {summaries ? <TokenTablePagination nextPageToken={page.nextPageToken} /> : null}
    </>
  )
}
