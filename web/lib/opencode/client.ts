import { OpenCode, type OpenCodeClient } from "@opencode/client"
import { gatewayAuthenticatedFetch, getGatewayBaseURL } from "@/lib/gateway/browser-runtime"

// createAgentOpencodeClient builds a browser OpenCode client that relies on
// gatewayAuthenticatedFetch to refresh scoped credentials when needed,
// including event stream reconnects. Coding checkouts scope every request,
// including the shared event stream, to their directory.
export async function createAgentOpencodeClient(
  agentName: string,
  workspaceId: string,
  directory?: string
): Promise<OpenCodeClient> {
  return OpenCode.make({
    baseUrl: `${await getGatewayBaseURL()}/api/opencode/${encodeURIComponent(agentName)}`,
    fetch: gatewayAuthenticatedFetch,
    headers: {
      "X-AgentZ-Workspace-ID": workspaceId,
      ...(directory && { "X-Opencode-Directory": encodeURIComponent(directory) }),
    },
  })
}
