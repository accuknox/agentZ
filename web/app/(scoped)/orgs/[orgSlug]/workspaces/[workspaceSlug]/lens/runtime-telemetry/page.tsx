import type { Metadata } from "next"
import { RuntimeTelemetryPage } from "@/features/lens/runtime-telemetry/runtime-telemetry-page"

export const metadata: Metadata = {
  title: "Runtime Telemetry",
}

export default function ProcessTelemetryPage(
  props: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/lens/runtime-telemetry">
) {
  return <RuntimeTelemetryPage {...props} tab="process" />
}
