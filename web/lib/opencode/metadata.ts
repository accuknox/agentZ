import * as z from "zod"
import { zChatAttachment, zMessageActor, zStepId } from "@/lib/gateway/client/zod.gen"

/**
 * agentzMetadata reads the keys AgentZ writes into OpenCode session and
 * message metadata. Anyone who can write metadata can write these keys too,
 * so a malformed value reads as absent rather than failing the others.
 */
export const agentzMetadata = z
  .object({
    "agentz.dev/actor": z.strictObject(zMessageActor.shape).optional().catch(undefined),
    "agentz.dev/attachments": z.array(zChatAttachment).optional().catch(undefined),
    "agentz.dev/input-id": z.uuid().optional().catch(undefined),
    "agentz.dev/steps": z.array(zStepId).optional().catch(undefined),
    "agentz.dev/workflow": z.string().optional().catch(undefined),
    "agentz.dev/workflow-run": z.string().optional().catch(undefined),
  })
  .catch({})
