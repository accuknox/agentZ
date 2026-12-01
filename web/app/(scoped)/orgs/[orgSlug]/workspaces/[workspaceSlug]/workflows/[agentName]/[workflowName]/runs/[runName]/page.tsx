import { RequestError } from "@/components/request-error"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { Suspense } from "react"
import { Skeleton } from "@/components/ui/skeleton"
import { listWebhookAPIKeyDisplaysCachedQuery } from "@/data/api-key.queries"
import { cancelStepBatchAction, cancelWorkflowRunAction } from "@/data/workflow-run.actions"
import {
  getStepsCachedQuery,
  getWorkflowRunCachedQuery,
  getWorkflowRunDefinitionCachedQuery,
} from "@/data/workflow-run.queries"
import { getWorkspaceScope } from "@/data/workspaces"
import { RunDetail } from "./run-detail"

export const metadata: Metadata = { title: "Run" }

type Props =
  PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/workflows/[agentName]/[workflowName]/runs/[runName]">

export default function WorkflowRunPage(props: Props) {
  return (
    <Suspense fallback={<RunSkeleton />}>
      <Run {...props} />
    </Suspense>
  )
}

async function Run({ params }: Props) {
  const { orgSlug, workspaceSlug, agentName, workflowName, runName } = await params
  const scope = await getWorkspaceScope(orgSlug, workspaceSlug)
  if (scope.kind !== "ready") notFound()
  const workspaceId = scope.workspace.id
  const workspacePath = `/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}`
  const [workflow, run, steps, keys] = await Promise.all([
    getWorkflowRunDefinitionCachedQuery(agentName, workflowName, runName, workspaceId),
    getWorkflowRunCachedQuery(agentName, workflowName, runName, workspaceId),
    getStepsCachedQuery(agentName, workflowName, runName, workspaceId),
    listWebhookAPIKeyDisplaysCachedQuery(workspaceId, agentName),
  ])
  if (run.error?.code === "not_found") return missingRoute()
  if (workflow.error) return <RequestError title="Could not load workflow" error={workflow.error} />
  if (run.error) return <RequestError title="Could not load workflow run" error={run.error} />
  if (steps.error) return <RequestError title="Could not load run steps" error={steps.error} />
  const actionScope = { basePath: workspacePath, workspaceId }
  const { schedule_name, webhook_api_key_id } = run.workflowRun
  const key = webhook_api_key_id ? keys[webhook_api_key_id] : undefined

  return (
    <>
      <RememberRoute />
      <RunDetail
        workspacePath={workspacePath}
        workspaceId={workspaceId}
        workflow={workflow.workflow}
        initialRun={run.workflowRun}
        initialSteps={steps.steps}
        trigger={schedule_name ?? (key ? key.name || key.display : undefined)}
        cancelRunAction={cancelWorkflowRunAction.bind(
          null,
          actionScope,
          agentName,
          workflowName,
          runName
        )}
        cancelBatchAction={cancelStepBatchAction.bind(
          null,
          actionScope,
          agentName,
          workflowName,
          runName
        )}
      />
    </>
  )
}

function RunSkeleton() {
  return (
    <div className="flex flex-col gap-3 border-t px-4 py-4 md:px-6">
      <Skeleton className="h-6 w-72" />
      <Skeleton className="h-4 w-96 max-w-full" />
      {Array.from({ length: 4 }, (_, index) => (
        <Skeleton key={index} className="h-9 w-full" />
      ))}
    </div>
  )
}
