"use client"

import { LoadingButton } from "@/components/interior/loading-button"
import { useFormStatus } from "react-dom"
import { RotateCcw } from "lucide-react"
import { AdministrationState } from "@/components/administration"
import { getWorkspace, type Workspace } from "@/lib/gateway/client"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { useRefreshWhenSettled } from "@/hooks/use-refresh-when-settled"
import { retryWorkspaceAction } from "@/features/workspaces/actions"

export function WorkspaceState({
  canRetry,
  orgSlug,
  workspace,
}: {
  canRetry: boolean
  orgSlug: string
  workspace: Workspace
}) {
  useRefreshWhenSettled({
    interval: 3000,
    pending: workspace.state === "provisioning",
    queryKey: ["workspace-provisioning", workspace.id],
    settled: async (signal) => {
      const result = await getWorkspace({
        baseUrl: await getGatewayBaseURL(),
        path: { workspaceId: workspace.id },
        signal,
      })
      if (result.error) throw new Error(result.error.message)
      return result.data.state !== "provisioning"
    },
  })

  if (workspace.state === "failed") {
    const retry = retryWorkspaceAction.bind(null, orgSlug, workspace.id)
    return (
      <AdministrationState
        actions={
          canRetry ? (
            <form action={retry}>
              <RetryButton />
            </form>
          ) : undefined
        }
        description={
          workspace.failure_reason ?? "Provisioning failed before the Workspace was ready."
        }
        kind="failed"
        title="Workspace provisioning failed"
      />
    )
  }

  if (workspace.state === "provisioning" || workspace.state === "deleting") {
    return <AdministrationState kind={workspace.state} />
  }

  return null
}

function RetryButton() {
  const { pending } = useFormStatus()

  return (
    <LoadingButton pending={pending} pendingLabel={"Retrying..."} type="submit">
      <RotateCcw data-icon="inline-start" />
      {"Retry provisioning"}
    </LoadingButton>
  )
}
