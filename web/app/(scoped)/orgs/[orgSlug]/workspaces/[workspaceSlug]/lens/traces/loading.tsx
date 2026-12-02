import { AdministrationPageHeader } from "@/components/administration"
import { EventsChartSkeleton } from "@/components/events-chart-skeleton"
import { LensFiltersSkeleton } from "@/app/(scoped)/orgs/[orgSlug]/workspaces/[workspaceSlug]/lens/lens-filters"
import { TracesTableSkeleton } from "@/app/(scoped)/orgs/[orgSlug]/workspaces/[workspaceSlug]/lens/traces/traces-table"

export default function Loading() {
  return (
    <div className="flex flex-1 flex-col gap-6">
      <AdministrationPageHeader title="Traces" />
      <div className="flex min-w-0 flex-1 flex-col">
        <LensFiltersSkeleton secondary />
        <EventsChartSkeleton />
        <TracesTableSkeleton copilotStudio={false} />
      </div>
    </div>
  )
}
