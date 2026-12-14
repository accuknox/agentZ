import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { Suspense } from "react"
import { getWorkflowCachedQuery } from "@/data/workflow.queries"
import { resolveWorkspace } from "@/data/workspaces"
import { Evaluations, EvaluationsSkeleton } from "@/features/workflows/evaluations/evaluations"

export const metadata: Metadata = { title: "Evaluations" }

type Props =
  PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/workflows/[agentName]/[workflowName]/evaluations">

export default function EvaluationsPage(props: Props) {
  return (
    <Suspense fallback={<EvaluationsSkeleton />}>
      <Content {...props} />
    </Suspense>
  )
}

async function Content({ params }: Props) {
  const { orgSlug, workspaceSlug, agentName, workflowName } = await params
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind !== "ready") notFound()
  const { workflow, error } = await getWorkflowCachedQuery(
    agentName,
    workflowName,
    scope.workspace.id
  )
  if (error) return <RequestError title="Could not load evaluations" error={error} />
  return (
    <>
      <RememberRoute />
      <Evaluations workflow={workflow} workspaceId={scope.workspace.id} />
    </>
  )
}
