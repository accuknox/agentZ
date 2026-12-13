import { RequestError } from "@/components/request-error"
import { Suspense, type ComponentProps } from "react"
import * as z from "zod"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
  type AdministrationPageScope,
} from "@/components/administration"
import { Plus } from "lucide-react"
import { Button } from "@/components/ui/button"
import { deleteScopedMcpFormAction, submitScopedMcpFormAction } from "@/features/mcps/actions"
import { listMcpConnectionsCachedQuery } from "@/data/mcp.queries"
import type { ListMcpConnectionsData } from "@/lib/gateway/client"
import { searchParamStringSchema, type SearchParamStringInput } from "@/lib/search-params"
import { McpTable, McpTableSkeleton } from "./mcp-table"
import { mcpOAuthCallbackURL } from "@/lib/mcp-oauth-callback-url"
import { NewMcpButton } from "./new-mcp-button"
import { resourceLabels } from "@/lib/resource-labels"
import { ScopedResourcePage, type ScopeParams } from "@/components/scoped-resource-page"
import { RememberRoute } from "@/data/route-memory"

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
      title={resourceLabels.mcp.collection}
    >
      {(scope) => (
        <>
          <RememberRoute />
          <McpPage
            basePath={`${scope.basePath}/mcps`}
            canCreate={scope.capabilities.create}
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
  basePath,
  canCreate,
  organizationId,
  pageScope,
  searchParams,
  workspaceId,
}: {
  basePath: string
  canCreate: boolean
  organizationId: string
  pageScope: AdministrationPageScope
  searchParams: Promise<SearchParams>
  workspaceId?: string
}) {
  const scope = { basePath, organizationId, workspaceId }
  const table = {
    canCreate,
    deleteMcpAction: deleteScopedMcpFormAction.bind(null, scope),
    workspaceId,
  }
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader
        actions={
          canCreate ? (
            <NewMcpButton
              oauthCallbackURL={mcpOAuthCallbackURL()}
              submitMcpAction={submitScopedMcpFormAction.bind(null, scope)}
            />
          ) : undefined
        }
        scope={pageScope}
        title={resourceLabels.mcp.collection}
      />
      <Suspense fallback={<McpTable {...table} />}>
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
  const result = await listMcpConnectionsCachedQuery(query, table.workspaceId)
  if (result.error)
    return <RequestError title="Could not load MCP connections" error={result.error} />
  return <McpTable {...table} page={result} />
}
