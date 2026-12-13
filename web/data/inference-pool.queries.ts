import "server-only"
import { cacheLife, cacheTag } from "next/cache"

import { privateCall, gatewayPage } from "./gateway"
import { allPages } from "@/lib/gateway/call"
import type { Page } from "@/data/types"
import {
  listInferencePools,
  type Error as GatewayError,
  type InferencePool,
} from "@/lib/gateway/client"
import { inferencePoolsTag } from "@/data/cache"

export type InferencePoolsResult =
  { pools: InferencePool[]; error: undefined } | { pools: undefined; error: GatewayError }

export type InferencePoolsPageResult = Page<"pools", InferencePool>

export async function listInferencePoolsPageCachedQuery(
  query: { limit: number; page_token?: string },
  workspaceId: string
): Promise<InferencePoolsPageResult> {
  "use cache: private"
  cacheLife("minutes")
  cacheTag(inferencePoolsTag, `${inferencePoolsTag}:${workspaceId}`)

  return gatewayPage(
    "pools",
    listInferencePools({ ...privateCall(workspaceId), query }),
    (data) => data.pools
  )
}

export async function listInferencePoolsCachedQuery(
  workspaceId: string
): Promise<InferencePoolsResult> {
  "use cache: private"
  cacheLife("minutes")
  cacheTag(inferencePoolsTag, `${inferencePoolsTag}:${workspaceId}`)

  const call = privateCall(workspaceId)
  const { data, error } = await allPages(
    (query) => listInferencePools({ ...call, query: query }),
    (page) => page.pools
  )
  return error ? { error, pools: undefined } : { pools: data, error: undefined }
}
