"use client"

import Link from "next/link"
import { Status, statuses } from "@/components/status"
import { RelativeDateTime } from "@/components/ui/table"
import type { WorkflowRunSummary } from "@/lib/gateway/client"
import { workflowRunPath } from "@/lib/workflow-routes"
import { currentRuns, useSeenRuns } from "./runs/runs"

const latest = { matches: () => true, admits: () => true, size: 1 }

/** The newest run's status, including runs started after the page loaded. */
export function LastRun({
  run,
  workspacePath,
  agentName,
  workflowName,
  workspaceId,
}: {
  run: WorkflowRunSummary | undefined
  workspacePath: string
  agentName: string
  workflowName: string
  workspaceId: string
}) {
  const seen = useSeenRuns(workspaceId, agentName, workflowName)
  const [current] = currentRuns(run ? [run] : [], seen, latest)

  return (
    <span className="flex items-center gap-1.5">
      <span className="text-muted-foreground">Last run</span>
      {current ? (
        <>
          <Link
            href={workflowRunPath(workspacePath, agentName, workflowName, current.name)}
            className="flex rounded-sm outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background"
          >
            <Status {...statuses.run[current.status]} />
          </Link>
          <RelativeDateTime value={current.started_at ?? current.created_at} />
        </>
      ) : (
        <Status status="pending" label="Never" className="text-muted-foreground" />
      )}
    </span>
  )
}
