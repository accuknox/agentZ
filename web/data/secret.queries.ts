import "server-only"
import { cacheLife, cacheTag } from "next/cache"

import { privateCall, gatewayPage } from "./gateway"
import type { Page } from "@/data/types"
import { listSecrets, type ListSecretsData, type SecretListItem } from "@/lib/gateway/client"

import { workspaceAgentSecretsTag, secretsTag } from "@/data/cache"

export type ListSecretsQueryResponse = Page<"items", SecretListItem>

export async function listSecretsCachedQuery(
  agentName: string,
  workspaceId: string,
  query?: ListSecretsData["query"]
): Promise<ListSecretsQueryResponse> {
  "use cache: private"
  cacheLife("minutes")
  cacheTag(secretsTag, workspaceAgentSecretsTag(workspaceId, agentName))

  return gatewayPage(
    "items",
    listSecrets({
      ...privateCall(workspaceId),
      path: { agentName },
      query,
    }),
    (data) => data.items
  )
}
