"use server"

import { invalidateResource } from "@/data/page-selection"
import { isRedirectError } from "next/dist/client/components/redirect-error"
import * as z from "zod"
import { createAgentOpencodeClient } from "@/lib/opencode/server-client"
import type { DeleteSessionFormState } from "@/data/types"
import { opencodeErrorMessage } from "@/components/blocks/chat/errors"

const deleteOpencodeSessionFormSchema = z.object({
  sessionID: z
    .string({ error: "OpenCode session ID is required" })
    .min(1, "OpenCode session ID is required"),
})

// deleteAgentSessionAction deletes one OpenCode session for a single agent.
export async function deleteAgentSessionAction(
  agentName: string,
  workspaceId: string,
  _: DeleteSessionFormState,
  formData: FormData
): Promise<DeleteSessionFormState> {
  const parsed = deleteOpencodeSessionFormSchema.safeParse(Object.fromEntries(formData))
  if (!parsed.success) {
    return {
      error: {
        code: "INVALID_FORM",
        message: "Invalid session ID",
      },
      success: false,
    }
  }

  try {
    const client = await createAgentOpencodeClient(agentName, workspaceId)
    await client.session.remove({ sessionID: parsed.data.sessionID })
    await invalidateResource(workspaceId, {
      agent_name: agentName,
      session_id: parsed.data.sessionID,
    })
    return {
      error: undefined,
      success: true,
    }
  } catch (err) {
    if (isRedirectError(err)) {
      throw err
    }

    return {
      error: {
        code: "OPENCODE_SESSION_DELETE_ERROR",
        message: opencodeErrorMessage(err, "Failed to delete session"),
      },
      success: false,
    }
  }
}
