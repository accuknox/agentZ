import { RemovalTable } from "@/components/removal-table"
import { CircleAlert } from "lucide-react"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { RelativeDateTime } from "@/components/ui/table"
import type { OrganizationRemoval as Removal } from "@/data/retirement"

/** Shows what is left of an organization's deletion, and the outcome afterwards. */
export function OrganizationRemoval({ orgSlug, removal }: { orgSlug: string; removal: Removal }) {
  const { clusters, completedAt, problem, workspaces } = removal
  const unverified = [...clusters, ...workspaces].some(({ outcome }) => outcome === "unverified")
  return (
    <section aria-label="Organization deletion" className="flex min-w-0 flex-col gap-4">
      <div className="px-4 md:px-6">
        <Alert variant={unverified ? "warning" : "default"}>
          <CircleAlert aria-hidden="true" />
          <AlertTitle>
            {completedAt ? "This organization was deleted" : "This organization is being deleted"}
          </AlertTitle>
          <AlertDescription>
            {completedAt ? (
              <p>
                Finished <RelativeDateTime value={completedAt} />.
                {unverified ? " Some cleanup could not be verified." : null}
              </p>
            ) : (
              <p>
                {problem ||
                  "Members no longer have access. Superadmins can follow the cleanup here."}
              </p>
            )}
          </AlertDescription>
        </Alert>
      </div>
      <RemovalTable title="Clusters" rows={clusters} orgSlug={completedAt ? undefined : orgSlug} />
      <RemovalTable title="Workspaces" rows={workspaces} />
    </section>
  )
}
