import type { Plugin } from "@opencode/plugin"

const workflowContext = `
Workflows are saved playbooks you run on demand or on a schedule. Each run executes in its own session, which can fan work out to isolated step pods running in parallel: scripts, or headless sub-agents. Design workflows that split big or slow work this way.

Find and read workflows with list_workflows and get_workflow. Start a run with start_workflow_run: it reports back to this conversation when it ends. Find runs with list_workflow_runs and get_workflow_run. Look inside any run with get_steps and artifact_get, which reach every step's status, log, outputs and sub-agent transcript, and read the orchestrator's transcript with \`opencode session export --standalone <session_id>\`. Stop a run with cancel_workflow_run.

- Call the workflow-creator skill before creating or revising workflow definitions.
- Call the workflow-scheduler skill before creating, changing, or deleting workflow schedules.
- Call the workflow-results skill before reviewing workflow results or recovering failed runs.

Continue only authorized work. Honor canceled work and paused or deleted schedules.
`.trim()

export default {
  id: "agentz.workflow-context",
  async setup(ctx) {
    // Sub-agent steps have no workflow tools.
    if (process.env.AGENTZ_WORKSPACE_TYPE !== "general") return
    await ctx.session.hook("context", (event) => {
      event.system.push({ type: "text", text: workflowContext })
    })
  },
} satisfies Plugin.Plugin
