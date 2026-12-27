import { ScopedResourcePage, type ScopeParams } from "@/components/scoped-resource-page"
import { RememberRoute } from "@/data/route-memory"
import { RequestError } from "@/components/request-error"
import { Suspense, type ComponentProps } from "react"
import * as z from "zod"
import { Plus } from "lucide-react"
import { FeatureButton, UnsupportedReason } from "@/components/cluster-features"
import { ClusterSelect } from "@/components/cluster-select"
import type { ResourceCluster } from "@/data/resource-target"
import { hostedTarget, targetHref } from "@/lib/resource-target"
import type { GatewayScope } from "@/lib/gateway/call"
import { deleteSandboxFormAction } from "@/features/sandboxes/actions"
import { serverCall } from "@/data/gateway"
import { listSandboxes } from "@/lib/gateway/client"
import { RelativeDateTime } from "@/components/ui/table"
import { TokenTablePagination } from "@/components/table-pagination"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
  type AdministrationPageScope,
} from "@/components/administration"
import { Button } from "@/components/ui/button"
import { SandboxTable, SandboxTableSkeleton } from "./sandbox-table"
import { searchParamStringSchema, type SearchParamStringInput } from "@/lib/search-params"
import type { ListSandboxesData, ResourceCapabilities } from "@/lib/gateway/client"

const sandboxesSearchParamsSchema = z.object({
  page_token: searchParamStringSchema,
  sort_by: searchParamStringSchema.pipe(z.enum(["name", "created_at"]).default("name")),
  sort_order: searchParamStringSchema.pipe(z.enum(["asc", "desc"]).default("asc")),
})

type SandboxesSearchParams = {
  page_token?: SearchParamStringInput
  sort_by?: SearchParamStringInput
  sort_order?: SearchParamStringInput
}

async function SandboxesPage({
  basePath,
  capabilities,
  clusters,
  pageScope,
  searchParams,
  scope,
}: {
  basePath: string
  capabilities: ResourceCapabilities
  clusters: ResourceCluster[]
  pageScope: AdministrationPageScope
  searchParams: Promise<SandboxesSearchParams>
  scope: GatewayScope
}) {
  const target = scope.installationId ?? (clusters.length ? hostedTarget : undefined)
  const actions = (
    <>
      {clusters.length ? <ClusterSelect clusters={clusters} value={scope.installationId} /> : null}
      {capabilities.create ? (
        <FeatureButton requires="Sandboxes" href={targetHref(`${basePath}/new`, target)}>
          <Plus data-icon="inline-start" />
          Add sandbox
        </FeatureButton>
      ) : null}
    </>
  )
  const table = {
    basePath,
    canCreate: capabilities.create,
    deleteSandboxAction: deleteSandboxFormAction.bind(null, { basePath, ...scope }),
    showOrganization: scope.workspaceId !== undefined,
    scope,
    target,
  }
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader actions={actions} scope={pageScope} title="Sandboxes" />
      <Suspense key={target} fallback={<SandboxTable {...table} />}>
        <Sandboxes searchParams={searchParams} table={table} />
      </Suspense>
    </div>
  )
}

type ScopedTable = Omit<ComponentProps<typeof SandboxTable>, "page"> & { scope: GatewayScope }

async function Sandboxes({
  searchParams,
  table,
}: {
  searchParams: Promise<SandboxesSearchParams>
  table: ScopedTable
}) {
  const parsed = sandboxesSearchParamsSchema.safeParse(await searchParams)
  if (!parsed.success)
    return (
      <RequestError
        resetFilters
        title="Invalid sandbox filters"
        description="Check the filters in this link and try again."
      />
    )
  const { page_token, sort_by, sort_order } = parsed.data
  const sorted = { ...table, sort: { by: sort_by, order: sort_order } }
  return (
    <Suspense fallback={<SandboxTable {...sorted} />}>
      <SandboxRows query={{ limit: 50, page_token, sort_by, sort_order }} table={sorted} />
    </Suspense>
  )
}

async function SandboxRows({
  query,
  table,
}: {
  query: ListSandboxesData["query"]
  table: ScopedTable
}) {
  const result = await listSandboxes({
    ...serverCall(table.scope.workspaceId, table.scope.organizationId, table.scope.installationId),
    query: { ...query, allow_summary: true },
  })
  if (result.error) {
    return <RequestError title="Could not load sandboxes" error={result.error} />
  }
  const { summaries, sandboxes, next_page_token } = result.data
  if (summaries) {
    return (
      <section className="space-y-4">
        <p className="text-sm text-muted-foreground">
          <UnsupportedReason feature="Sandboxes">
            Live configuration is unavailable.
          </UnsupportedReason>{" "}
          Showing the last confirmed sandbox status.
        </p>
        <ul className="divide-y">
          {summaries.map((item) => (
            <li key={item.name} className="flex items-center gap-4 py-3 text-sm">
              <span className="flex-1 font-medium">{item.name}</span>
              <span className="capitalize">{item.state}</span>
              <RelativeDateTime value={item.confirmed_at} />
            </li>
          ))}
        </ul>
        <TokenTablePagination nextPageToken={next_page_token} />
      </section>
    )
  }
  return (
    <SandboxTable {...table} page={{ sandboxes, nextPageToken: next_page_token }} query={query} />
  )
}

export function SandboxesRoute({
  params,
  searchParams,
  workspace = false,
}: {
  params: ScopeParams
  searchParams: Promise<Record<string, string | string[] | undefined>>
  workspace?: boolean
}) {
  return (
    <ScopedResourcePage
      fallback={
        <div className="flex min-w-0 flex-1 flex-col gap-6">
          <AdministrationPageHeaderSkeleton
            actions={
              <Button disabled>
                <Plus data-icon="inline-start" />
                Add sandbox
              </Button>
            }
            scope
            title="Sandboxes"
          />
          <SandboxTableSkeleton workspace={workspace} />
        </div>
      }
      params={params}
      searchParams={searchParams}
      resource="sandboxes"
      title="Sandboxes"
    >
      {(scope) => (
        <>
          <RememberRoute />
          <SandboxesPage
            basePath={`${scope.basePath}/sandboxes`}
            capabilities={scope.capabilities}
            clusters={scope.clusters}
            pageScope={scope.pageScope}
            searchParams={searchParams}
            scope={{
              organizationId: scope.organizationId,
              workspaceId: scope.workspaceId,
              installationId: scope.workspaceId ? undefined : scope.cluster?.id,
            }}
          />
        </>
      )}
    </ScopedResourcePage>
  )
}
