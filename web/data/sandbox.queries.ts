import "server-only"
import { cacheLife, cacheTag } from "next/cache"

import { privateCall, gatewayPage, serverCall } from "./gateway"
import { listSandboxes, type ListSandboxesData } from "@/lib/gateway/client"
import type { ListSandboxActionResponse } from "@/data/types"
import { sandboxesTag } from "@/data/cache"

export async function listSandboxesCachedQuery(
  query?: ListSandboxesData["query"],
  workspaceId?: string
): Promise<ListSandboxActionResponse> {
  "use cache: private"
  cacheLife("hours")
  cacheTag(sandboxesTag, `${sandboxesTag}:${workspaceId ?? "organization"}`)

  return gatewayPage(
    "sandboxes",
    listSandboxes({ ...privateCall(workspaceId), query }),
    (data) => data.sandboxes
  )
}

export async function findSandbox(name: string, workspaceId?: string) {
  const call = serverCall(workspaceId)
  let page_token: string | undefined
  do {
    const result = await listSandboxes({ ...call, query: { limit: 200, page_token } })
    if (result.error) return { error: result.error }
    const sandbox = result.data.sandboxes.find((item) => item.name === name)
    if (sandbox) return { sandbox }
    page_token = result.data.next_page_token
  } while (page_token)
  return {}
}
