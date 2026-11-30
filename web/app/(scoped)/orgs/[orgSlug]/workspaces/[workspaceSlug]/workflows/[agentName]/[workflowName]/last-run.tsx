"use client"

import type { Route } from "next"
import Link from "next/link"
import {
  experimental_streamedQuery as streamedQuery,
  queryOptions,
  useQuery,
} from "@tanstack/react-query"
import { Status, statuses } from "@/components/status"
import { RelativeDateTime } from "@/components/ui/table"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import {
  watchWorkflowRuns,
  type WatchWorkflowRunsResponse,
  type WorkflowRunSummary,
} from "@/lib/gateway/client"

const finished = new Set<WorkflowRunSummary["status"]>(["Succeeded", "Failed", "Unacked"])

/** The newest run's status, followed live until the run finishes. */
export function LastRun({
  run,
  runsPath,
  agentName,
  workspaceId,
}: {
  run: WorkflowRunSummary
  runsPath: string
  agentName: string
  workspaceId: string
}) {
  const query = useQuery(
    queryOptions({
      enabled: !finished.has(run.status),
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
        streamFn: async ({ signal }) => {
          const result = await watchWorkflowRuns({
            baseUrl: await getGatewayBaseURL(),
            body: { run_names: [run.name] },
            headers: { "X-AgentZ-Workspace-ID": workspaceId },
            path: { agentName, workflowName: run.workflow_name },
            signal,
          })
          return result.stream
        },
      }),
      queryKey: ["watchLastWorkflowRun", workspaceId, agentName, run.workflow_name, run.name],
      refetchOnWindowFocus: false,
      retry: true,
      retryDelay: (attempt) => Math.min(1000 * 2 ** attempt, 10_000),
      staleTime: Infinity,
    })
  )
  const current = query.data ?? run

  return (
    <span className="flex items-center gap-1.5">
      <span className="text-muted-foreground">Last run</span>
      <Link
        href={`${runsPath}/${encodeURIComponent(current.name)}` as Route}
        className="rounded-sm outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring"
      >
        <Status {...statuses.run[current.status]} />
      </Link>
      <RelativeDateTime value={current.started_at ?? current.created_at} />
    </span>
  )
}
