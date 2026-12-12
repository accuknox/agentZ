import "server-only"

import { redirect } from "next/navigation"
import { OpenCode, type OpenCodeClient } from "@opencode/client"
import { currentGatewayAuthToken } from "@/lib/gateway/auth"
import { GatewayUnauthorizedError } from "@/lib/gateway/errors"
import { serverGatewayBaseURL } from "@/lib/gateway/server-base-url"
import { signInURL } from "@/lib/sign-in-redirect"

// createAgentOpencodeClient builds an OpenCode client for a single agent.
export async function createAgentOpencodeClient(
  agentName: string,
  workspaceId: string
): Promise<OpenCodeClient> {
  let gatewayToken: string
  try {
    gatewayToken = await currentGatewayAuthToken(workspaceId)
  } catch (error) {
    if (error instanceof GatewayUnauthorizedError) {
      redirect(signInURL({ error: "session_expired" }))
    }
    throw error
  }

  return OpenCode.make({
    baseUrl: `${serverGatewayBaseURL()}/api/opencode/${encodeURIComponent(agentName)}`,
    headers: { Authorization: `Bearer ${gatewayToken}` },
  })
}
