import { AdministrationPageHeader } from "@/components/administration"
import { McpGraphSkeleton } from "@/app/(scoped)/orgs/[orgSlug]/workspaces/[workspaceSlug]/lens/mcp/mcp-graph"
import { LensFiltersSkeleton } from "@/app/(scoped)/orgs/[orgSlug]/workspaces/[workspaceSlug]/lens/lens-filters"

export default function Loading() {
  return (
    <div className="flex flex-1 flex-col gap-6">
      <AdministrationPageHeader title="MCP Observability" />
      <div className="flex min-w-0 flex-1 flex-col">
        <LensFiltersSkeleton secondary />
        <McpGraphSkeleton />
      </div>
    </div>
  )
}
