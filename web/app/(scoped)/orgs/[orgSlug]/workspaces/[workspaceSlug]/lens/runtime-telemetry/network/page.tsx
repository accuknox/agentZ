import type { Metadata } from "next"
import { RuntimeTelemetryPage } from "@/features/lens/runtime-telemetry/runtime-telemetry-page"

export const metadata: Metadata = {
  title: "Network Telemetry",
}

export default function NetworkPage(
  props: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/lens/runtime-telemetry/network">
) {
  return <RuntimeTelemetryPage {...props} tab="network" />
}
