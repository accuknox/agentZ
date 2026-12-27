import {
  experimental_streamedQuery as streamedQuery,
  queryOptions,
  useQuery,
} from "@tanstack/react-query"
import { active } from "@/features/workflows/run-view"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import {
  watchWorkflowRuns,
  type WatchWorkflowRunsResponse,
  type WorkflowRunSummary,
} from "@/lib/gateway/client"
import { follow } from "@/lib/stream"

const newestFirst = (a: WorkflowRunSummary, b: WorkflowRunSummary) =>
  Date.parse(b.created_at) - Date.parse(a.created_at) || a.name.localeCompare(b.name)

/** The latest state the workflow's run stream reported for each run, by name. */
export type SeenRuns = ReadonlyMap<string, { run: WorkflowRunSummary; deleted: boolean }>

const nothingSeen: SeenRuns = new Map()

/**
 * useSeenRuns follows every run of the workflow. All views of a workflow in a
 * tab share one stream because browsers allow few connections per host.
 */
export function useSeenRuns(workspaceId: string, agentName: string, workflowName: string) {
  const query = useQuery(
    queryOptions({
      queryKey: ["watchWorkflowRuns", workspaceId, agentName, workflowName] as const,
      queryFn: streamedQuery<WatchWorkflowRunsResponse & { deleted: boolean }, SeenRuns>({
        initialValue: nothingSeen,
        reducer: (seen, { workflow_runs, deleted }) => {
          const next = new Map(seen)
          for (const run of workflow_runs) next.set(run.name, { run, deleted })
          return next
        },
        refetchMode: "reset",
        streamFn: ({ signal }) =>
          follow(signal, async (connection) => {
            let deleted = false
            const { stream } = await watchWorkflowRuns({
              baseUrl: await getGatewayBaseURL(),
              // Without names the gateway streams the newest runs, including ones created later.
              body: {},
              headers: { "X-AgentZ-Workspace-ID": workspaceId },
              path: { agentName, workflowName },
              signal: connection,
              sseMaxRetryAttempts: 1,
              // Only the SSE event name marks a deletion. The stream yields just the data.
              onSseEvent: (event) => {
                deleted = event.event === "DELETE"
              },
            })
            return (async function* () {
              for await (const event of stream) yield { ...event, deleted }
            })()
          }),
      }),
      // Every new view joins the open stream, or reopens one that closed.
      refetchOnMount: "always",
      refetchOnReconnect: "always",
      refetchOnWindowFocus: false,
      staleTime: Infinity,
      structuralSharing: false,
    })
  )
  return query.data ?? nothingSeen
}

/** A run stays while it matches the filters. A run not yet listed joins when the page admits it. */
export function currentRuns(
  rows: WorkflowRunSummary[],
  seen: SeenRuns,
  page: {
    matches: (run: WorkflowRunSummary) => boolean
    admits: (run: WorkflowRunSummary) => boolean
    size: number
  }
) {
  const byName = new Map(rows.map((row) => [row.name, row]))
  for (const [name, { run, deleted }] of seen) {
    const listed = byName.get(name)
    // Delivery can settle after execution. A stale stream cannot reopen either.
    const latest =
      listed && !active(listed) && (active(run) || listed.delivery_status !== "Pending")
        ? listed
        : run
    if (deleted || !page.matches(latest)) {
      byName.delete(name)
      continue
    }
    if (listed || page.admits(latest)) byName.set(name, latest)
  }
  return [...byName.values()].sort(newestFirst).slice(0, page.size)
}
