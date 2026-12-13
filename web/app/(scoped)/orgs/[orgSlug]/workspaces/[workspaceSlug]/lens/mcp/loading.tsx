import { AdministrationPageHeader } from "@/components/administration"
import { McpGraphSkeleton } from "@/features/lens/mcp/mcp-graph-skeleton"
import { LensFiltersSkeleton } from "@/features/lens/lens-filters-skeleton"

export default function Loading() {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader title="MCP Observability" />
      <div className="flex min-w-0 flex-1 flex-col">
        <LensFiltersSkeleton secondary />
        <McpGraphSkeleton />
      </div>
    </div>
  )
}
