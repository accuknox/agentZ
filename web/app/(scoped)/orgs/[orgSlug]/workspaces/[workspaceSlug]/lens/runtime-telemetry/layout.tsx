import { Suspense } from "react"
import { AdministrationPageHeader } from "@/components/administration"
import {
  TelemetryTabs,
  TelemetryTabsSkeleton,
} from "@/features/lens/runtime-telemetry/telemetry-tabs"

type Props = LayoutProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/lens/runtime-telemetry">

export default function RuntimeTelemetryLayout({ children, params }: Props) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader
        tabs={
          <Suspense fallback={<TelemetryTabsSkeleton />}>
            <Tabs params={params} />
          </Suspense>
        }
        title="Runtime Telemetry"
      />
      {children}
    </div>
  )
}

async function Tabs({ params }: Pick<Props, "params">) {
  const { orgSlug, workspaceSlug } = await params
  return (
    <TelemetryTabs
      basePath={`/orgs/${orgSlug}/workspaces/${workspaceSlug}/lens/runtime-telemetry`}
    />
  )
}
