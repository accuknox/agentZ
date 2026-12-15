import "server-only"
import { cacheLife, cacheTag } from "next/cache"
import { privateCall, gatewayPage } from "./gateway"
import type { Page } from "@/data/types"
import {
  listMcpConnections,
  type ListMcpConnectionsData,
  type McpConnectionSummary,
} from "@/lib/gateway/client"
import { mcpsTag } from "@/data/cache"

type ListMcpConnectionsQueryResponse = Page<"mcpConnections", McpConnectionSummary>

export async function listMcpConnectionsCachedQuery(
  query?: ListMcpConnectionsData["query"],
  workspaceId?: string,
  organizationId?: string
): Promise<ListMcpConnectionsQueryResponse> {
  "use cache: private"
  cacheLife("minutes")
  cacheTag(mcpsTag, `${mcpsTag}:${workspaceId ?? "organization"}`)

  return gatewayPage(
    "mcpConnections",
    listMcpConnections({ ...privateCall(workspaceId, organizationId), query }),
    (data) => data.mcp_connections
  )
}
