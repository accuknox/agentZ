import type { Workspace } from "@/lib/gateway/client"

export function workspacePlacement(workspace: Pick<Workspace, "installation_id" | "placement">) {
  return workspace.installation_id ? `Cluster · ${workspace.placement}` : workspace.placement
}
