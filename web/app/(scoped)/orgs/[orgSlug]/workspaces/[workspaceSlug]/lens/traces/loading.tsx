import { AdministrationPageHeader } from "@/components/administration"
import { EventsChartSkeleton } from "@/components/events-chart-skeleton"
import { LensFiltersSkeleton } from "@/features/lens/lens-filters-skeleton"
import { TracesTableSkeleton } from "@/features/lens/traces/traces-grid"

export default function Loading() {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader title="Traces" />
      <div className="flex min-w-0 flex-1 flex-col">
        <LensFiltersSkeleton secondary />
        <EventsChartSkeleton />
        <TracesTableSkeleton copilotStudio={false} />
      </div>
    </div>
  )
}
