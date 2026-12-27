import { RequestError } from "@/components/request-error"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { Suspense } from "react"
import { listWebhookAPIKeyDisplaysCachedQuery } from "@/data/api-key.queries"
import { cancelWorkflowRunAction } from "@/features/workflows/runs/actions"
import {
  getStepsCachedQuery,
  getWorkflowRunCachedQuery,
  getWorkflowRunDefinitionCachedQuery,
} from "@/data/workflow-run.queries"
import { resolveWorkspace } from "@/data/workspaces"
import { RunDetail, RunDetailSkeleton } from "@/features/workflows/runs/run-detail"

export const metadata: Metadata = { title: "Run" }

type Props =
  PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/workflows/[agentName]/[workflowName]/runs/[runName]">

export default function WorkflowRunPage(props: Props) {
  return (
    <Suspense fallback={<RunDetailSkeleton graph={false} />}>
      <SelectedView {...props} />
    </Suspense>
  )
}

async function SelectedView(props: Props) {
  const { view } = await props.searchParams
  return (
    <Suspense fallback={<RunDetailSkeleton graph={view === "graph"} />}>
      <Run {...props} />
    </Suspense>
  )
}

async function Run({ params }: Props) {
  const { orgSlug, workspaceSlug, agentName, workflowName, runName } = await params
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind !== "ready") notFound()
  const workspaceId = scope.workspace.id
  const workspacePath = `/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}`
  const [workflow, run, steps, keys] = await Promise.all([
    getWorkflowRunDefinitionCachedQuery(agentName, workflowName, runName, workspaceId),
    getWorkflowRunCachedQuery(agentName, workflowName, runName, workspaceId),
    getStepsCachedQuery(agentName, runName, workspaceId),
    listWebhookAPIKeyDisplaysCachedQuery(workspaceId, agentName),
  ])
  if (run.error?.code === "not_found") return missingRoute()
  if (workflow.error) return <RequestError title="Could not load workflow" error={workflow.error} />
  if (run.error) return <RequestError title="Could not load workflow run" error={run.error} />
  // A customer cluster keeps its steps, so an offline or pruned run shows without them.
  if (steps.error && !run.workflowRun.revision)
    return <RequestError title="Could not load run steps" error={steps.error} />
  const actionScope = { basePath: workspacePath, workspaceId }
  const { schedule_name, webhook_api_key_id } = run.workflowRun
  const keyLabel = webhook_api_key_id ? keys[webhook_api_key_id] : undefined

  return (
    <>
      <RememberRoute />
      <RunDetail
        workspacePath={workspacePath}
        workspaceId={workspaceId}
        workflow={workflow.workflow}
        initialRun={run.workflowRun}
        initialSteps={steps.steps ?? { batches: [], steps: [] }}
        stepsUnavailable={steps.error !== undefined}
        trigger={schedule_name ?? keyLabel}
        cancelRunAction={cancelWorkflowRunAction.bind(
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
