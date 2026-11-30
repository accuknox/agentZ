import { RequestError } from "@/components/request-error"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { Suspense } from "react"
import { Skeleton } from "@/components/ui/skeleton"
import { getWorkflowRunCachedQuery } from "@/data/workflow-run.queries"
import { getWorkflowCachedQuery } from "@/data/workflow.queries"
import { getWorkspaceScope } from "@/data/workspaces"
import { WorkflowRunGraph } from "./workflow-run-graph"

export const metadata: Metadata = { title: "Run" }

type Props =
  PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/workflows/[agentName]/[workflowName]/runs/[runName]">

export default function WorkflowRunPage(props: Props) {
  return (
    <Suspense fallback={<Skeleton className="flex-1 rounded-none border-t" />}>
      <Run {...props} />
    </Suspense>
  )
}

async function Run({ params }: Props) {
  const { orgSlug, workspaceSlug, agentName, workflowName, runName } = await params
  const scope = await getWorkspaceScope(orgSlug, workspaceSlug)
  if (scope.kind !== "ready") notFound()
  const workspaceId = scope.workspace.id
  const [workflow, run] = await Promise.all([
    getWorkflowCachedQuery(agentName, workflowName, workspaceId),
    getWorkflowRunCachedQuery(agentName, workflowName, runName, workspaceId),
  ])
  if (run.error?.code === "not_found") return missingRoute()
  if (workflow.error) return <RequestError title="Could not load workflow" error={workflow.error} />
  if (run.error) return <RequestError title="Could not load workflow run" error={run.error} />
  return (
    <>
      <RememberRoute />
      <WorkflowRunGraph
        agentName={agentName}
        workflow={workflow.workflow}
        workflowRun={run.workflowRun}
        workspaceId={workspaceId}
      />
    </>
  )
}
