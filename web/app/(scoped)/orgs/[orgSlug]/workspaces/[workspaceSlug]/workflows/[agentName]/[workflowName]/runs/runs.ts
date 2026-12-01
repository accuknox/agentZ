import type { WatchWorkflowRunsResponse, WorkflowRunSummary } from "@/lib/gateway/client"

const newestFirst = (a: WorkflowRunSummary, b: WorkflowRunSummary) =>
  Date.parse(b.created_at) - Date.parse(a.created_at) || a.name.localeCompare(b.name)

export type RunsEvent = WatchWorkflowRunsResponse & { deleted: boolean }

/** A run stays while it matches the filters; a run not yet listed joins when the page admits it. */
export function applyRunsEvent(
  rows: WorkflowRunSummary[],
  { workflow_runs, deleted }: RunsEvent,
  page: {
    matches: (run: WorkflowRunSummary) => boolean
    admits: (run: WorkflowRunSummary) => boolean
    size: number
  }
) {
  const byName = new Map(rows.map((row) => [row.name, row]))
  for (const run of workflow_runs) {
    if (deleted || !page.matches(run)) byName.delete(run.name)
    else if (byName.has(run.name) || page.admits(run)) byName.set(run.name, run)
  }
  return [...byName.values()].sort(newestFirst).slice(0, page.size)
}
