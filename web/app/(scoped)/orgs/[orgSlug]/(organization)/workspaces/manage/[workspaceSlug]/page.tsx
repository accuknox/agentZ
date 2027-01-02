import { workspacePlacement } from "@/features/workspaces/placement"
import { Skeleton } from "@/components/ui/skeleton"
import { RequestError } from "@/components/request-error"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { deleteWorkspaceAction } from "@/features/workspaces/actions"
import { AdministrationState } from "@/components/administration"
import { DestructiveConfirmationDialog } from "@/components/destructive-confirmation-dialog"
import { getDestructiveImpact } from "@/data/operations"
import { resolveWorkspace } from "@/data/workspaces"
import { WorkspaceGeneralForm } from "@/features/workspaces/workspace-general-form"

export const metadata = { title: "Summary" }

type Props = PageProps<"/orgs/[orgSlug]/workspaces/manage/[workspaceSlug]">

export default function ManageWorkspacePage(props: Props) {
  return (
    <Suspense
      fallback={
        <div className="flex min-w-0 flex-col gap-10">
          <div aria-label="Loading workspace" className="flex flex-col gap-4" role="status">
            <div className="flex h-7 items-center px-4 md:px-6">
              <Skeleton className="h-5 w-40" />
            </div>
            <div className="flex h-5 items-center px-4 md:px-6">
              <Skeleton className="h-3.5 w-48" />
            </div>
            <div className="flex max-w-3xl flex-col gap-5 px-4 md:px-6">
              <div className="flex flex-col gap-2">
                <div className="flex h-lh items-center text-sm leading-snug">
                  <Skeleton className="h-3.5 w-10" />
                </div>
                <Skeleton className="h-8 w-full" />
              </div>
              <div className="flex justify-end">
                <Skeleton className="h-8 w-38.5" />
              </div>
            </div>
          </div>
          <WorkspaceDeleteSkeleton />
        </div>
      }
    >
      <ManageWorkspace {...props} />
    </Suspense>
  )
}

async function ManageWorkspace({ params }: Props) {
  const { orgSlug, workspaceSlug } = await params
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind === "error")
    return <RequestError title="Could not load this workspace" error={scope.error} />
  if (scope.scope.kind !== "ready" || !scope.scope.organization.superadmin) {
    return <AdministrationState kind="forbidden" />
  }
  if (scope.kind !== "ready") return missingRoute()
  return (
    <div className="flex min-w-0 flex-col gap-10">
      <RememberRoute />
      <section className="flex flex-col gap-4">
        <h2 className="px-4 text-lg font-medium md:px-6">Workspace Details</h2>
        <p className="px-4 text-sm text-muted-foreground md:px-6">
          Placement · {workspacePlacement(scope.workspace)}
        </p>
        <WorkspaceGeneralForm
          name={scope.workspace.name}
          orgSlug={orgSlug}
          workspaceId={scope.workspace.id}
        />
      </section>
      <Suspense fallback={<WorkspaceDeleteSkeleton />}>
        <WorkspaceDelete orgSlug={orgSlug} workspaceId={scope.workspace.id} />
      </Suspense>
    </div>
  )
}

function WorkspaceDeleteSkeleton() {
  return (
    <div className="flex max-w-3xl items-center justify-between gap-3 px-4 pb-6 md:px-6">
      <Skeleton className="h-5 w-40" />
      <Skeleton className="h-8 w-37" />
    </div>
  )
}

async function WorkspaceDelete({ orgSlug, workspaceId }: { orgSlug: string; workspaceId: string }) {
  const impact = await getDestructiveImpact(orgSlug, {
    operation: "workspace_delete",
    targetId: workspaceId,
    targetType: "workspace",
  })
  if (impact === undefined) return <AdministrationState kind="forbidden" />
  if (impact === null) return missingRoute()

  return (
    <section className="flex max-w-3xl items-center justify-between gap-3 px-4 pb-6 md:px-6">
      <h2 className="text-lg font-medium">Delete workspace</h2>
      <DestructiveConfirmationDialog
        action={deleteWorkspaceAction.bind(null, orgSlug, workspaceId)}
        fingerprint={impact.fingerprint}
        items={impact.items}
        submitLabel="Delete Workspace"
        successMessage="Workspace deletion requested"
        title={`Delete ${impact.targetLabel}?`}
      />
    </section>
  )
}
