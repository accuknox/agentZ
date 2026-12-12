import type { Metadata } from "next"
import { RuntimeTelemetryPage } from "@/features/lens/runtime-telemetry/runtime-telemetry-page"

export const metadata: Metadata = {
  title: "File Telemetry",
}

export default function FilePage(
  props: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/lens/runtime-telemetry/file">
) {
  return <RuntimeTelemetryPage {...props} tab="file" />
}
