import type { Route } from "next"
import type { Cluster, Error as GatewayError } from "@/lib/gateway/client"

export const hostedTarget = "hosted"

export function isClusterTarget(cluster: Cluster) {
  return !cluster.removal
}

/** A retired cluster is deleted or abandoned for good, so its last report is only history. */
export function isClusterRetired({ removal }: Pick<Cluster, "removal">) {
  return removal !== undefined && removal.state !== "pending"
}

export function workspacePlacements(clusters: Cluster[]) {
  const placements = clusters
    .filter(isClusterTarget)
    .map(({ id, name, placement_enabled, availability }) => ({
      id,
      name,
      selectable:
        placement_enabled && (availability.state === "available" || availability.state === "full"),
      message: placement_enabled
        ? availability.message
        : "New workspaces are disabled on this cluster.",
    }))
  return placements.some((target) => target.selectable) ? placements : []
}

/** Names the cluster in every link, so a form can never save to one chosen in another tab. */
export function targetHref(path: string, target?: string) {
  return (target ? `${path}?cluster=${target}` : path) as Route
}

const clusterFailures = ["cluster_incompatible", "cluster_unavailable", "configuration_unavailable"]

/** Whether a request failed because of its cluster, so the rest of the page can still be shown. */
export function isClusterFailure(error: GatewayError | undefined) {
  return error !== undefined && clusterFailures.includes(error.code)
}
