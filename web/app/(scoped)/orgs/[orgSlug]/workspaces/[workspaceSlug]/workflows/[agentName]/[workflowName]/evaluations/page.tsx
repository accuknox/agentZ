import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { Suspense } from "react"
import { getWorkflowCachedQuery } from "@/data/workflow.queries"
import { getWorkspaceScope } from "@/data/workspaces"
import { Evaluations, EvaluationsSkeleton } from "./evaluations"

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
  const scope = await getWorkspaceScope(orgSlug, workspaceSlug)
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
