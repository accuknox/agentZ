import { Suspense } from "react"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
} from "@/components/administration"
import { EventsChartSkeleton } from "@/components/events-chart-skeleton"
import { LensFiltersSkeleton } from "@/features/lens/lens-filters-skeleton"
import {
  TelemetryTableSkeleton,
  TelemetryTabs,
  TelemetryTabsSkeleton,
} from "@/features/lens/runtime-telemetry/telemetry-tabs"

export default function RuntimeTelemetryLayout(
  props: LayoutProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/lens/runtime-telemetry">
) {
  return (
    <Suspense
      fallback={
        <div className="flex min-w-0 flex-1 flex-col gap-6" role="status">
          <span className="sr-only">Loading runtime telemetry</span>
          <AdministrationPageHeaderSkeleton
            tabs={<TelemetryTabsSkeleton />}
            title="Runtime Telemetry"
          />
          <div className="flex min-w-0 flex-1 flex-col">
            <LensFiltersSkeleton />
            <EventsChartSkeleton />
            <TelemetryTableSkeleton />
          </div>
        </div>
      }
    >
      <RuntimeTelemetry {...props} />
    </Suspense>
  )
}

async function RuntimeTelemetry({
  children,
  params,
}: LayoutProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/lens/runtime-telemetry">) {
  const { orgSlug, workspaceSlug } = await params
  const basePath = `/orgs/${orgSlug}/workspaces/${workspaceSlug}/lens/runtime-telemetry`
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader
        tabs={<TelemetryTabs basePath={basePath} />}
        title="Runtime Telemetry"
      />
      {children}
    </div>
  )
}
