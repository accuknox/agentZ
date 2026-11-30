import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { createWorkflow, zError } from "../lib/gateway"
import { zCreateWorkflowBody } from "../lib/gateway/client/zod.gen"
import {
  formatRequestValidationError,
  validateWorkflowDefinition,
  workflowAgentName,
  workflowErrorOutput,
} from "../lib/workflow"

const workflowInputSchema = z.object({
  type: z.enum(["string", "integer", "number", "boolean"]),
  description: z.string().min(1).max(1024).optional(),
  required: z.boolean(),
  default: z.union([z.string(), z.number(), z.boolean()]).optional(),
  enum: z
    .array(z.union([z.string(), z.number(), z.boolean()]))
    .min(1)
    .optional(),
  minLength: z.number().int().min(0).max(2048).optional(),
  maxLength: z.number().int().min(0).max(2048).optional(),
  pattern: z.string().min(1).max(1024).optional(),
  format: z.enum(["email", "uri", "uuid", "date", "date-time"]).optional(),
  minimum: z.number().optional(),
  maximum: z.number().optional(),
  exclusiveMinimum: z.number().optional(),
  exclusiveMaximum: z.number().optional(),
  multipleOf: z.number().gt(0).optional(),
})

const input = z.object({
  replace: z
    .boolean()
    .optional()
    .describe(
      "Replace the complete workflow definition while preserving its schedules, runs, threads, and webhook keys. Read its definition first."
    ),
  inputs: z
    .record(z.string().min(1), workflowInputSchema)
    .optional()
    .describe(
      "Optional flat object keyed by input name. " +
        "Each value must be a typed schema object with explicit fields like type, required, default, and enum. " +
        'Plain strings like {target_url: "string"} and extra JSON Schema metadata are NOT valid.'
    ),
  arbitrary_json: z
    .object({
      description: z.string().min(1).max(1024).optional(),
      default_payload: z.any().optional(),
    })
    .optional()
    .describe(
      "Optional arbitrary JSON input contract. Use this instead of inputs when the workflow accepts one free-form JSON payload."
    ),
  workflow_name: z
    .string()
    .min(1)
    .max(32)
    .regex(/^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/)
    .describe(
      "Stable DNS-label workflow identifier scoped to this agent, for example triage-review."
    ),
  title: z
    .string()
    .min(1)
    .max(256)
    .describe("Short human title that explains the workflow's purpose."),
  summary: z
    .string()
    .min(1)
    .max(4096)
    .describe("High-level summary of the overall workflow, its trigger, and intended end state."),
  nodes: z
    .array(
      z.object({
        name: z
          .string()
          .min(1)
          .max(64)
          .regex(/^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/),
        instructions: z.string().min(1).max(16384),
        goal: z.string().min(1).max(2048),
        done_criteria: z.string().min(1).max(2048),
        preferred_skills: z
          .array(
            z
              .string()
              .min(1)
              .max(64)
              .regex(/^[a-z0-9]+(-[a-z0-9]+)*$/)
          )
          .optional(),
        preferred_tools: z.array(z.string().min(1).max(128)).optional(),
      })
    )
    .min(1)
    .describe(
      "All workflow nodes. Each node must define concrete instructions, goal, done_criteria and can optionally declare preferred_skills and preferred_tools."
    ),
  edges: z
    .array(
      z.object({
        source: z
          .string()
          .min(1)
          .max(64)
          .regex(/^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/),
        target: z
          .string()
          .min(1)
          .max(64)
          .regex(/^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/),
        branch_label: z.string().max(256),
        condition_summary: z.string().max(1024),
      })
    )
    .describe(
      "Directed edges between nodes. Use branch_label for branch names. " +
        "When a node has multiple outgoing edges, every outgoing edge must define a non-empty branch_label and condition_summary."
    ),
})

const description = `
Create or replace a reusable workflow DAG.

Call the workflow-creator skill before creating or revising a saved workflow definition.
Use replace: true for an authorized revision; replacement preserves workflow identity, schedules, runs, threads, and webhook keys.
`.trim()

export default {
  name: "create_workflow",
  description,
  input,
  options: { codemode: false },
  async execute(args, context) {
    const agentName = workflowAgentName()
    if (!agentName) {
      await context.progress({
        title: "Workflow creation unavailable",
        reason: "missing_agent_name",
      })
      return {
        content:
          "AGENTZ_AGENT_NAME is not set. Configure the agent runtime before using create_workflow.",
      }
    }

    await context.progress({
      title: `Create workflow ${args.workflow_name}`,
      agent_name: agentName,
      workflow_name: args.workflow_name,
    })

    const bodyResult = zCreateWorkflowBody.safeParse(args)
    if (!bodyResult.success) {
      const issues = bodyResult.error.issues.map((issue) => ({
        path: issue.path.length > 0 ? issue.path.join(".") : "request",
        message: issue.message,
      }))
      await context.progress({
        title: "Workflow save failed",
        agent_name: agentName,
        workflow_name: args.workflow_name,
        reason: "invalid_request_body",
        issues,
      })
      return {
        content: formatRequestValidationError("Workflow save request validation failed.", issues),
      }
    }

    const body = bodyResult.data
    const validationIssues = validateWorkflowDefinition(body)
    if (validationIssues.length > 0) {
      await context.progress({
        title: "Workflow save failed",
        agent_name: agentName,
        workflow_name: body.workflow_name,
        reason: "invalid_workflow_definition",
        issues: validationIssues,
      })
      return {
        content: formatRequestValidationError(
          "Workflow definition validation failed.",
          validationIssues
        ),
      }
    }

    const result = await createWorkflow({
      path: { agentName },
      body,
      throwOnError: false,
    })
    if (result.data) {
      await context.progress({
        title: `Workflow ${result.data.workflow_name} saved`,
        agent_name: result.data.agent_name,
        workflow_name: result.data.workflow_name,
        node_count: result.data.nodes.length,
        edge_count: result.data.edges.length,
      })
      return {
        content:
          `Saved workflow ${result.data.workflow_name} for agent ` +
          `${result.data.agent_name} with ${result.data.nodes.length} nodes ` +
          `and ${result.data.edges.length} edges.`,
      }
    }

    const error = zError.safeParse(result.error)
    if (!error.success) {
      await context.progress({
        title: "Workflow save failed",
        agent_name: agentName,
        reason: "unexpected_error",
      })
      return {
        content:
          `Workflow save failed for agent ${agentName}, and the service ` +
          "returned an unexpected error shape.",
      }
    }

    await context.progress({
      title: "Workflow save failed",
      agent_name: agentName,
      workflow_name: args.workflow_name,
      code: error.data.code,
      errors: error.data.errors ?? [],
    })

    if (error.data.code === "conflict") {
      return {
        content:
          `Workflow ${args.workflow_name} already exists for agent ${agentName}. ` +
          "Read the saved definition and use replace: true with the complete revised definition.",
      }
    }

    return { content: workflowErrorOutput(error.data) }
  },
} satisfies Info<typeof input>
