import * as z from "zod"
import {
  zAgentName,
  zAgentAppearance,
  zAgent,
  zAgentOpencodeConfig,
  zResourceReference,
  zSkillName,
} from "@/lib/gateway/client/zod.gen"
import { sandboxNameSchema } from "./sandbox"

const agentNameInputSchema = z
  .string({ error: "Agent name is required" })
  .trim()
  .min(1, "Agent name is required")
  .max(32, "Agent name must be at most 32 characters")
  .regex(/^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/, "Use lowercase letters, numbers, and hyphens")
  .pipe(zAgentName)
  .refine((name) => name !== "mcp-connection" && name !== "step-executor", "Agent name is reserved")

const autoArchiveHoursMessage = "Enter whole hours from 0 to 8760 (one year)"

export const createAgentSimpleFormSchema = z.object({
  name: agentNameInputSchema,
  appearance: zAgentAppearance,
  autoArchiveHours: z
    .int({ error: autoArchiveHoursMessage })
    .min(0, autoArchiveHoursMessage)
    .max(8760, autoArchiveHoursMessage)
    .pipe(zAgent.shape.auto_archive_hours),
  sandbox: zResourceReference.extend({ name: sandboxNameSchema }),
  skills: z.array(zResourceReference.extend({ name: zSkillName })),
  browserEnabled: z.boolean(),
  memoryEnabled: z.boolean(),
  instruction: zAgentOpencodeConfig.shape.instruction.unwrap(),
  overrideBaseInstructions: z.boolean(),
})

export type AgentFormValues = z.infer<typeof createAgentSimpleFormSchema>
