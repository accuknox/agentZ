import type { Plugin } from "@opencode/plugin"

const workflowContext = `
Use list_workflows to discover saved workflows and get_workflow to read their definitions.

- Call the workflow-creator skill before creating or revising workflow definitions.
- Call the workflow-scheduler skill before creating, changing, or deleting workflow schedules.
- Call the workflow-results skill before reviewing workflow results or recovering failed runs.

Continue only authorized work. Honor canceled work and paused or deleted schedules.
`.trim()

export default {
  id: "agentz.workflow-context",
  async setup(ctx) {
    if (process.env.AGENTZ_WORKSPACE_TYPE === "coding") return
    await ctx.session.hook("context", (event) => {
      event.system.push({ type: "text", text: workflowContext })
    })
  },
} satisfies Plugin.Plugin
