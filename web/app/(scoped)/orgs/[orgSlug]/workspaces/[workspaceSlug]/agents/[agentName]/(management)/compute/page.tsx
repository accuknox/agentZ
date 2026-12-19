import { Suspense } from "react"
import { AdministrationState } from "@/components/administration"
import { RequestError } from "@/components/request-error"
import { getWorkspaceAgent } from "@/data/agent.queries"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import { resolveWorkspace } from "@/data/workspaces"
import { AgentComputeView, ComputeSkeleton } from "@/features/agents/agent-compute"

export const metadata = { title: "Compute" }

type Props = PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/agents/[agentName]/compute">

export default function ComputePage(props: Props) {
  return (
    <Suspense fallback={<ComputeSkeleton />}>
      <ComputeContent {...props} />
    </Suspense>
  )
}

async function ComputeContent({ params }: Props) {
  const { orgSlug, workspaceSlug, agentName } = await params
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind === "error")
    return <RequestError title="Could not load this workspace" error={scope.error} />
  if (scope.kind !== "ready") return missingRoute()

  const result = await getWorkspaceAgent(scope.workspace.id, agentName)
  if (result?.error) return <RequestError title="Could not load this agent" error={result.error} />
  if (!result) return missingRoute()
  if (!result.data.capabilities.use) return <AdministrationState kind="forbidden" />
  if (!result.data.capabilities.compute) return missingRoute()

  return (
    <>
      <RememberRoute />
      <AgentComputeView
        workspaceId={scope.workspace.id}
        agentName={agentName}
        createdAt={result.data.created_at}
      />
    </>
  )
}
