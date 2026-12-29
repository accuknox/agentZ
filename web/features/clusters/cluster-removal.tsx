"use client"

import { useState } from "react"
import { CircleAlert, Trash2, Unlink } from "lucide-react"
import { ConfirmDeleteDialog } from "@/components/confirm-delete-dialog"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { RelativeDateTime } from "@/components/ui/table"
import { abandonClusterAction, deleteClusterAction } from "@/features/clusters/actions"
import { cn } from "@/lib/utils"
import type { Cluster, ClusterDependencies } from "@/lib/gateway/client"
import { DisconnectCluster } from "./cluster-enrollment"

// In the order a person resolves them.
const dependencyLabels: [keyof ClusterDependencies, one: string, many: string][] = [
  ["workspaces", "workspace", "workspaces"],
  ["deleting_workspaces", "workspace still being deleted", "workspaces still being deleted"],
  ["agents", "agent", "agents"],
  [
    "pending_credentials",
    "credential waiting for the cluster",
    "credentials waiting for the cluster",
  ],
  ["pending_changes", "change waiting for the cluster", "changes waiting for the cluster"],
]

/** Deletes a cluster, or gives up on one whose cleanup cannot be confirmed. */
export function ClusterRemoval({ cluster, orgSlug }: { cluster: Cluster; orgSlug: string }) {
  const [confirming, setConfirming] = useState<"delete" | "abandon">()
  const { joined, removal } = cluster
  const finished = removal?.finished_at ? (
    <>
      {" "}
      <RelativeDateTime value={removal.finished_at} />
    </>
  ) : null
  const pending = removal?.state === "pending"
  const inUse = (cluster.dependencies?.workspaces ?? 0) > 0
  const remaining = dependencyLabels.flatMap(([key, one, many]) => {
    const count = cluster.dependencies?.[key] ?? 0
    return count > 0 ? [`${count} ${count === 1 ? one : many}`] : []
  })
  let effect = "Deleting this registration cancels any unused invitation."
  if (joined) {
    effect = "Deleting removes the organization’s resources. The worker stays installed."
  }
  if (inUse) {
    effect = "Delete its workspaces first."
  }

  return (
    <section
      aria-labelledby="cluster-removal"
      className={cn("flex flex-col gap-3 px-4 py-5", removal && "border-t md:px-6")}
    >
      <h2 className="flex items-center gap-2 text-sm font-medium" id="cluster-removal">
        <Trash2 aria-hidden className="size-4 text-muted-foreground" />
        Removal
      </h2>
      {removal?.state === "abandoned" ? (
        <Alert variant="warning">
          <CircleAlert aria-hidden="true" />
          <AlertTitle>Cleanup was not verified</AlertTitle>
          <AlertDescription>
            This cluster was abandoned
            {finished}. Data may remain there and work may still be running. Ask its administrator
            to uninstall AgentZ.
          </AlertDescription>
        </Alert>
      ) : null}
      {removal?.state === "deleted" ? (
        <p className="text-sm text-muted-foreground">
          {joined ? "The cluster confirmed the removal" : "Registration deleted"}
          {finished}.{" "}
          {joined
            ? "Its administrator can now uninstall AgentZ. Dependencies they manage were left in place."
            : "This cluster never joined."}
        </p>
      ) : null}
      {pending ? (
        <p className="text-sm" role="status">
          {removal.message ?? "Deletion requested."}
        </p>
      ) : null}
      {removal ? null : <p className="text-sm text-muted-foreground">{effect}</p>}
      {remaining.length > 0 && (!removal || pending) ? (
        <ul className="space-y-1 text-sm font-medium">
          {remaining.map((dependency) => (
            <li key={dependency}>{dependency}</li>
          ))}
        </ul>
      ) : null}
      {!removal || pending ? (
        <div className="flex flex-wrap gap-2">
          {pending && cluster.enrollment?.state === "active" ? (
            <DisconnectCluster cluster={cluster} orgSlug={orgSlug} />
          ) : null}
          {removal ? null : (
            <Button
              disabled={inUse}
              onClick={() => setConfirming("delete")}
              type="button"
              variant="destructive"
            >
              <Trash2 data-icon="inline-start" />
              Delete cluster
            </Button>
          )}
          {joined && cluster.connection.state !== "connected" ? (
            <Button onClick={() => setConfirming("abandon")} type="button" variant="outline">
              <Unlink data-icon="inline-start" />
              Abandon
            </Button>
          ) : null}
        </div>
      ) : null}
      <DeleteClusterDialog
        cluster={cluster}
        onOpenChange={(open) => open || setConfirming(undefined)}
        open={confirming === "delete"}
        orgSlug={orgSlug}
      />
      <ConfirmDeleteDialog
        action={() => abandonClusterAction(orgSlug, cluster.id)}
        confirmLabel="Hold to abandon"
        description="You permanently lose access. Pending encrypted values are discarded. Workspaces become read-only. Data may remain and work may keep running."
        onOpenChange={(open) => open || setConfirming(undefined)}
        open={confirming === "abandon"}
        success="Cluster abandoned"
        title={`Abandon ${cluster.name}?`}
      />
    </section>
  )
}

export function DeleteClusterDialog({
  cluster,
  orgSlug,
  open,
  onOpenChange,
}: {
  cluster: Cluster
  orgSlug: string
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  return (
    <ConfirmDeleteDialog
      action={() => deleteClusterAction(orgSlug, cluster.id)}
      description={
        cluster.joined
          ? "Deletion finishes when the cluster confirms. If disconnected, rejoin it to finish."
          : "This deletes the registration and cancels any unused invitation. The cluster does not need to connect."
      }
      onOpenChange={onOpenChange}
      open={open}
      success="Cluster deletion requested"
      title={`Delete ${cluster.name}?`}
    />
  )
}
