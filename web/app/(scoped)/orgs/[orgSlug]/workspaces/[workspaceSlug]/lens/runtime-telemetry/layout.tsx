import { Suspense } from "react"
import { AdministrationLoadingState, AdministrationPageHeader } from "@/components/administration"
import { TelemetryTabs } from "@/features/lens/runtime-telemetry/telemetry-tabs"

export default function RuntimeTelemetryLayout(
  props: LayoutProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/lens/runtime-telemetry">
) {
  return (
    <Suspense fallback={<AdministrationLoadingState />}>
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
