"use client"

import Link from "next/link"
import {
  experimental_streamedQuery as streamedQuery,
  queryOptions,
  useQuery,
} from "@tanstack/react-query"
import { active } from "@/components/blocks/workflow/run-view"
import { Status, statuses } from "@/components/status"
import { RelativeDateTime } from "@/components/ui/table"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import {
  watchWorkflowRuns,
  type WatchWorkflowRunsResponse,
  type WorkflowRunSummary,
} from "@/lib/gateway/client"
import { follow } from "@/lib/stream"
import { workflowRunPath } from "@/lib/workflow-routes"

/** The newest run's status, followed live until the run finishes. */
export function LastRun({
  run,
  workspacePath,
  agentName,
  workspaceId,
}: {
  run: WorkflowRunSummary
  workspacePath: string
  agentName: string
  workspaceId: string
}) {
  const query = useQuery(
    queryOptions({
      enabled: active(run),
      placeholderData: run,
      queryFn: streamedQuery<
        WatchWorkflowRunsResponse,
        WorkflowRunSummary,
        readonly ["watchLastWorkflowRun", string, string, string, string]
      >({
        initialValue: run,
        reducer: (current, event) =>
          event.workflow_runs.find((next) => next.name === run.name) ?? current,
        refetchMode: "reset",
        // The stream follows only this run, so it ends once the run does; a
        // newer run reaches the page as a new run prop.
        streamFn: async function* ({ signal }) {
          const events = follow(signal, async (connection) => {
            const result = await watchWorkflowRuns({
              baseUrl: await getGatewayBaseURL(),
              body: { run_names: [run.name] },
              headers: { "X-AgentZ-Workspace-ID": workspaceId },
              path: { agentName, workflowName: run.workflow_name },
              signal: connection,
              sseMaxRetryAttempts: 1,
            })
            return result.stream
          })
          for await (const event of events) {
            yield event
            if (event.workflow_runs.some((next) => next.name === run.name && !active(next))) return
          }
        },
      }),
      queryKey: ["watchLastWorkflowRun", workspaceId, agentName, run.workflow_name, run.name],
      refetchOnWindowFocus: false,
      staleTime: Infinity,
    })
  )
  // A finished run never changes, so it outranks whatever the stream last said.
  const current = active(run) ? (query.data ?? run) : run

  return (
    <span className="flex items-center gap-1.5">
      <span className="text-muted-foreground">Last run</span>
      <Link
        href={workflowRunPath(workspacePath, agentName, current.workflow_name, current.name)}
        className="rounded-sm outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring"
      >
        <Status {...statuses.run[current.status]} />
      </Link>
      <RelativeDateTime value={current.started_at ?? current.created_at} />
    </span>
  )
}
