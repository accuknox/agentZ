import { RelativeDateTime } from "@/components/ui/table"
import type { WorkflowPublication } from "@/lib/gateway/client"

/** Whether new runs can start. A workflow in a hosted workspace has no publication. */
export function runnable(publication: WorkflowPublication | undefined) {
  if (!publication) return true
  const deleting = publication.change?.action === "delete" && publication.change.state === "pending"
  return publication.active_revision !== undefined && !deleting
}

/** Names a change its cluster has not applied, for lists. */
export function changeLabel({ active_revision, change }: WorkflowPublication) {
  if (!change) return undefined
  if (change.state === "rejected") return active_revision ? "Update not published" : "Not published"
  if (change.action === "delete") return "Deleting"
  return active_revision ? "Publishing update" : "Publishing"
}

export function Publication({ publication }: { publication: WorkflowPublication }) {
  const { active_revision: active, published_at: publishedAt, change } = publication
  return (
    <>
      {active ? (
        <span className="flex items-center gap-1.5">
          <span className="text-muted-foreground">Active version</span>
          <code title={active}>{shortRevision(active)}</code>
          {publishedAt ? <RelativeDateTime value={publishedAt} /> : null}
        </span>
      ) : null}
      {change ? (
        <span role="status" className="basis-full text-muted-foreground">
          {explain(change, active !== undefined)} Submitted by{" "}
          {change.actor.name ?? change.actor.email ?? "an agent"}{" "}
          <RelativeDateTime value={change.at} className="inline" />.
        </span>
      ) : null}
    </>
  )
}

export const shortRevision = (revision: string) => revision.slice(0, 8)

function explain(change: NonNullable<WorkflowPublication["change"]>, active: boolean) {
  if (change.action === "delete")
    return "Waiting for the cluster to confirm deletion. Runs and schedules there may continue until then."
  if (change.state === "pending")
    return active
      ? "The cluster has not confirmed a newer version. Runs use the active version until it does."
      : "The cluster has not confirmed the first version, so this workflow cannot run yet."
  return active
    ? "A newer version was not published. Runs still use the active version."
    : "The first version was not published, so this workflow cannot run."
}
