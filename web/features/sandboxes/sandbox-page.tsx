import { ScopedResourcePage, type ScopeParams } from "@/components/scoped-resource-page"
import { RememberRoute } from "@/data/route-memory"
import { RequestError } from "@/components/request-error"
import { Suspense, type ComponentProps } from "react"
import Link from "next/link"
import * as z from "zod"
import { Plus } from "lucide-react"
import type { Route } from "next"
import type { GatewayScope } from "@/lib/gateway/call"
import { deleteSandboxFormAction } from "@/features/sandboxes/actions"
import { listSandboxesCachedQuery } from "@/data/sandbox.queries"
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
  pageScope,
  searchParams,
  scope,
}: {
  basePath: string
  capabilities: ResourceCapabilities
  pageScope: AdministrationPageScope
  searchParams: Promise<SandboxesSearchParams>
  scope: GatewayScope
}) {
  const createAction = capabilities.create ? (
    <Button asChild>
      <Link href={`${basePath}/new` as Route}>
        <Plus data-icon="inline-start" />
        Add sandbox
      </Link>
    </Button>
  ) : undefined
  const table = {
    basePath,
    canCreate: capabilities.create,
    deleteSandboxAction: deleteSandboxFormAction.bind(null, { basePath, ...scope }),
    showOrganization: scope.workspaceId !== undefined,
    scope,
  }
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader actions={createAction} scope={pageScope} title="Sandboxes" />
      <Suspense fallback={<SandboxTable {...table} />}>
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
  const result = await listSandboxesCachedQuery(query, table.scope)
  if (result.error) {
    return <RequestError title="Could not load sandboxes" error={result.error} />
  }
  return <SandboxTable {...table} page={result} query={query} />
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
      resource="sandboxes"
      title="Sandboxes"
    >
      {(scope) => (
        <>
          <RememberRoute />
          <SandboxesPage
            basePath={`${scope.basePath}/sandboxes`}
            capabilities={scope.capabilities}
            pageScope={scope.pageScope}
            searchParams={searchParams}
            scope={{ organizationId: scope.organizationId, workspaceId: scope.workspaceId }}
          />
        </>
      )}
    </ScopedResourcePage>
  )
}
