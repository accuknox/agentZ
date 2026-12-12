import "server-only"

import { gatewayQuery, gatewayPage } from "./gateway"
import type { Page } from "@/data/types"
import { listSecrets, type ListSecretsData, type SecretListItem } from "@/lib/gateway/client"

import { agentSecretsTag, secretsTag } from "@/data/cache"

export type ListSecretsQueryResponse = Page<"items", SecretListItem>

export async function listSecretsCachedQuery(
  agentName: string,
  workspaceId: string,
  query?: ListSecretsData["query"]
): Promise<ListSecretsQueryResponse> {
  "use cache: private"

  return gatewayPage(
    "items",
    listSecrets({
      ...gatewayQuery(
        workspaceId,
        secretsTag,
        "minutes",
        `${agentSecretsTag(agentName)}:${workspaceId}`
      ),
      path: { agentName },
      query,
    }),
    (data) => data.items
  )
}
