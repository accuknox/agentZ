"use client"

import { useState } from "react"
import type { Route } from "next"
import { useRouter } from "next/navigation"
import { Blocks, Bot, CircleAlert, Clock, KeyRound, ListTodo, Trash2, Unlink } from "lucide-react"
import { ConfirmDeleteDialog } from "@/components/confirm-delete-dialog"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  RelativeDateTime,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { abandonClusterAction, deleteClusterAction } from "@/features/clusters/actions"
import { cn } from "@/lib/utils"
import type { Cluster } from "@/lib/gateway/client"
import { DisconnectCluster } from "./cluster-enrollment"

// In the order a person resolves them.
const dependencyRows = [
  ["workspaces", "Workspaces", Blocks],
  ["deleting_workspaces", "Workspaces being deleted", Clock],
  ["agents", "Agents", Bot],
  ["pending_credentials", "Pending credentials", KeyRound],
  ["pending_changes", "Pending changes", ListTodo],
] as const

/** Deletes a cluster, or gives up on one whose cleanup cannot be confirmed. */
export function ClusterRemoval({ cluster, orgSlug }: { cluster: Cluster; orgSlug: string }) {
  const router = useRouter()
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
  const remaining = dependencyRows.flatMap(([key, label, Icon]) => {
    const count = cluster.dependencies?.[key] ?? 0
    return count > 0 ? [{ key, label, Icon, count }] : []
  })
  let effect = "Deleting this registration cancels any unused invitation."
  if (joined) {
    effect = "Deleting removes the organization’s resources. The worker stays installed."
  }
  if (inUse) {
    effect = "Delete this cluster’s workspaces first."
  }

  return (
    <section
      aria-labelledby="cluster-removal"
      className={cn("flex flex-col gap-4 py-5", removal && "border-t")}
    >
      <div className={cn("flex flex-wrap items-center gap-3 px-4", removal && "md:px-6")}>
        <div className="min-w-0 flex-1 basis-40 space-y-1">
          <h2 className="flex items-center gap-2 text-sm font-medium" id="cluster-removal">
            <Trash2 aria-hidden className="size-4 text-muted-foreground" />
            Removal
          </h2>
          {!removal ? <p className="text-sm text-muted-foreground">{effect}</p> : null}
          {pending ? (
            <p className="text-sm" role="status">
              {removal.message ?? "Deletion requested."}
            </p>
          ) : null}
        </div>
        {!removal || pending ? (
          <div className="ml-auto flex flex-wrap justify-end gap-2 empty:hidden">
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
      </div>
      {removal?.state === "abandoned" ? (
        <Alert variant="warning" className="mx-4 w-auto md:mx-6">
          <CircleAlert aria-hidden="true" />
          <AlertTitle>Cleanup was not verified</AlertTitle>
          <AlertDescription>
            This cluster was abandoned
            {finished}. Data may remain there and work may still be running. Ask its administrator
            to uninstall AgentZ.
          </AlertDescription>
        </Alert>
      ) : null}
      {remaining.length > 0 && (!removal || pending) ? (
        <Table aria-labelledby="cluster-removal" className="w-full" pageGutters={pending}>
          <TableHeader>
            <TableRow>
              <TableHead>Resource</TableHead>
              <TableHead className="text-right">Count</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {remaining.map(({ key, label, Icon, count }) => (
              <TableRow key={key}>
                <TableCell className="whitespace-normal">
                  <span className="flex items-center gap-2">
                    <Icon aria-hidden className="size-4 shrink-0 text-muted-foreground" />
                    {label}
                  </span>
                </TableCell>
                <TableCell className="text-right font-medium tabular-nums">{count}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      ) : null}
      <DeleteClusterDialog
        cluster={cluster}
        onDeleted={() => router.push(`/orgs/${orgSlug}/clusters` as Route)}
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
  onDeleted,
}: {
  cluster: Cluster
  orgSlug: string
  open: boolean
  onOpenChange: (open: boolean) => void
  onDeleted?: () => void
}) {
  return (
    <ConfirmDeleteDialog
      action={async () => {
        const result = await deleteClusterAction(orgSlug, cluster.id)
        if (result.success) onDeleted?.()
        return result
      }}
      description={
        cluster.joined
          ? "Deletion finishes when the cluster confirms. Its administrator can then uninstall AgentZ. If disconnected, rejoin it to finish."
          : "This deletes the registration and cancels any unused invitation. The cluster does not need to connect."
      }
      onOpenChange={onOpenChange}
      open={open}
      success="Cluster deletion requested"
      title={`Delete ${cluster.name}?`}
    />
  )
}
