import type { Plugin } from "@opencode/plugin"
import type { Info, Metadata } from "@opencode/plugin/promise/tool"

import { trackInputs } from "../lib/input"
import artifactGet from "../tools/artifact_get"
import artifactPut from "../tools/artifact_put"
import cancelSteps from "../tools/cancel_steps"
import cancelWorkflowRun from "../tools/cancel_workflow_run"
import createDashboard from "../tools/create_dashboard"
import createWorkflow from "../tools/create_workflow"
import createWorkflowSchedule from "../tools/create_workflow_schedule"
import deleteDashboard from "../tools/delete_dashboard"
import deleteWorkflowSchedule from "../tools/delete_workflow_schedule"
import deleteWorkflows from "../tools/delete_workflows"
import getDashboard from "../tools/get_dashboard"
import getSteps from "../tools/get_steps"
import getWorkflow from "../tools/get_workflow"
import getWorkflowRun from "../tools/get_workflow_run"
import journal from "../tools/journal"
import listDashboards from "../tools/list_dashboards"
import listWorkflowRuns from "../tools/list_workflow_runs"
import listWorkflowSchedules from "../tools/list_workflow_schedules"
import listWorkflows from "../tools/list_workflows"
import memory from "../tools/memory"
import publishDashboardData from "../tools/publish_dashboard_data"
import queryDashboard from "../tools/query_dashboard"
import updateDashboard from "../tools/update_dashboard"
import reportProgress from "../tools/report_progress"
import runSteps from "../tools/run_steps"
import setWorkflowRunStatus from "../tools/set_workflowrun_status"
import startWorkflowRun from "../tools/start_workflow_run"
import updateWorkflowSchedule from "../tools/update_workflow_schedule"
import waitSteps from "../tools/wait_steps"

// OpenCode keeps progress metadata only on failed calls. Keep the latest
// update on completed calls too, so their titles survive a reload.
function keepProgress(tool: Info): Info {
  return {
    ...tool,
    async execute(input, context) {
      let progress: Metadata = {}
      const result = await tool.execute(input, {
        ...context,
        progress: (update) => {
          progress = update
          return context.progress(update)
        },
      })
      return { ...result, metadata: { ...progress, ...result.metadata } }
    },
  }
}

// The rendered per-Agent configuration denies the tools an Agent must not see.
// These tools act as the Agent through the gateway, so a pod without the
// Agent's gateway token, such as a sub-agent step, gets none of them.
export default {
  id: "agentz.tools",
  async setup(ctx) {
    // Worktree removal shares the edit permission, so filter the registry directly.
    await ctx.tool.transform((tools) => {
      tools.remove("opencode_list_mcp_events")
      tools.remove("opencode_list_mcp_resources")
      tools.remove("opencode_read_mcp_resource")
      tools.remove("opencode_session_rename")
      tools.remove("opencode_worktree_create")
      tools.remove("opencode_worktree_list")
      tools.remove("opencode_worktree_remove")
    })
    if (!process.env.AGENTZ_GATEWAY_TOKEN_PATH) return
    const inputs = await trackInputs(ctx)
    const all = [
      reportProgress,
      createWorkflow,
      getWorkflow,
      listWorkflows,
      deleteWorkflows(ctx),
      listWorkflowRuns,
      getWorkflowRun,
      startWorkflowRun(ctx, inputs),
      cancelWorkflowRun,
      setWorkflowRunStatus(ctx),
      runSteps(ctx, inputs),
      getSteps(ctx, inputs),
      waitSteps(ctx, inputs),
      artifactGet(ctx, inputs),
      artifactPut(ctx, inputs),
      cancelSteps(ctx, inputs),
      createWorkflowSchedule,
      updateWorkflowSchedule,
      deleteWorkflowSchedule(ctx),
      listWorkflowSchedules,
      createDashboard,
      getDashboard,
      queryDashboard,
      updateDashboard(ctx),
      listDashboards,
      deleteDashboard(ctx),
      publishDashboardData(ctx),
      memory,
      journal,
    ]
    await ctx.tool.transform((tools) => all.forEach((tool) => tools.add(keepProgress(tool))))
    return inputs.stop
  },
} satisfies Plugin.Plugin
