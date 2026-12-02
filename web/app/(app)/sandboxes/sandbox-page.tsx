import { RequestError } from "@/components/request-error"
import { Suspense, type ComponentProps } from "react"
import Link from "next/link"
import * as z from "zod"
import { Plus } from "lucide-react"
import type { Route } from "next"
import { deleteSandboxFormAction } from "@/data/sandbox.actions"
import { listSandboxesCachedQuery } from "@/data/sandbox.queries"
import { AdministrationPageHeader, type AdministrationPageScope } from "@/components/administration"
import { Button } from "@/components/ui/button"
import { SandboxTable } from "./sandbox-table"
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

export default async function SandboxesPage({
  basePath,
  capabilities,
  pageScope,
  searchParams,
  workspaceId,
}: {
  basePath: string
  capabilities: ResourceCapabilities
  pageScope: AdministrationPageScope
  searchParams: Promise<SandboxesSearchParams>
  workspaceId?: string
}) {
  const table = {
    basePath,
    canCreate: capabilities.create,
    deleteSandboxAction: deleteSandboxFormAction.bind(null, { basePath, workspaceId }),
    showOrganization: workspaceId !== undefined,
  }
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader
        actions={
          capabilities.create ? (
            <Button asChild>
              <Link href={`${basePath}/new` as Route}>
                <Plus data-icon="inline-start" />
                Add sandbox
              </Link>
            </Button>
          ) : undefined
        }
        scope={pageScope}
        title="Sandboxes"
      />
      <Suspense fallback={<SandboxTable {...table} />}>
        <Sandboxes searchParams={searchParams} table={table} workspaceId={workspaceId} />
      </Suspense>
    </div>
  )
}

async function Sandboxes({
  searchParams,
  table,
  workspaceId,
}: {
  searchParams: Promise<SandboxesSearchParams>
  table: Omit<ComponentProps<typeof SandboxTable>, "page" | "sort">
  workspaceId?: string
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
      <SandboxRows
        query={{ limit: 50, page_token, sort_by, sort_order }}
        table={sorted}
        workspaceId={workspaceId}
      />
    </Suspense>
  )
}

async function SandboxRows({
  query,
  table,
  workspaceId,
}: {
  query: ListSandboxesData["query"]
  table: Omit<ComponentProps<typeof SandboxTable>, "page">
  workspaceId?: string
}) {
  const result = await listSandboxesCachedQuery(query, workspaceId)
  if (result.error) {
    return <RequestError title="Could not load sandboxes" error={result.error} />
  }
  return <SandboxTable {...table} page={result} />
}
