import * as z from "zod"

const apiKeyTypeSchema = z.enum(["agent", "webhook"], {
  error: "Select an API key type.",
})
const apiKeyExpirySchema = z.enum(["none", "7", "30", "90", "365"], {
  error: "Select an API key expiry.",
})
export const createAPIKeyFormSchema = z
  .object({
    type: apiKeyTypeSchema,
    name: z
      .string({ error: "Name is required" })
      .trim()
      .min(1, "Name is required")
      .max(32, "Name must be at most 32 characters"),
    expiresInDays: apiKeyExpirySchema,
    agentNames: z
      .array(z.string().trim().min(1, "Agent name is required"))
      .max(200, "Select at most 200 agents."),
    workflows: z
      .array(
        z.object({
          agentName: z.string().trim().min(1, "Workflow Agent is required"),
          workflowName: z.string().trim().min(1, "Workflow name is required"),
        })
      )
      .max(500, "Select at most 500 workflows."),
  })
  .refine((value) => value.type !== "agent" || value.agentNames.length > 0, {
    path: ["agentNames"],
    message: "Select at least one agent.",
  })
  .refine((value) => value.type !== "webhook" || value.workflows.length > 0, {
    path: ["workflows"],
    message: "Select at least one workflow.",
  })

export type CreateAPIKeyFormValues = z.infer<typeof createAPIKeyFormSchema>

type APIKeyTarget = CreateAPIKeyFormValues["workflows"][number]

/** targetKey identifies a key's target: an Agent, or Agent/workflow for a webhook key. */
export function targetKey({ agentName, workflowName }: APIKeyTarget) {
  return workflowName ? `${agentName}/${workflowName}` : agentName
}

/** parseTarget reverses targetKey. */
export function parseTarget(key: string): APIKeyTarget {
  const [agentName = "", workflowName = ""] = key.split("/")
  return { agentName, workflowName }
}
