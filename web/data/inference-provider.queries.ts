import "server-only"
import { cacheLife, cacheTag } from "next/cache"
import { privateCall, gatewayPage } from "./gateway"
import { allPages, type GatewayScope } from "@/lib/gateway/call"
import type { Page } from "@/data/types"
import {
  listInferenceProviders,
  type Error as GatewayError,
  type InferenceProvider,
} from "@/lib/gateway/client"
import { inferenceProvidersTag } from "@/data/cache"

type InferenceProvidersResult =
  | {
      providers: InferenceProvider[]
      error: undefined
    }
  | {
      providers: undefined
      error: GatewayError
    }

type InferenceProvidersPageResult = Page<"providers", InferenceProvider>

export async function listInferenceProvidersPageCachedQuery(
  query: { limit: number; page_token?: string },
  { workspaceId, organizationId }: GatewayScope
): Promise<InferenceProvidersPageResult> {
  "use cache: private"
  cacheLife("minutes")
  cacheTag(inferenceProvidersTag, `${inferenceProvidersTag}:${workspaceId ?? "organization"}`)

  return gatewayPage(
    "providers",
    listInferenceProviders({ ...privateCall(workspaceId, organizationId), query }),
    (data) => data.providers
  )
}

export async function listInferenceProvidersCachedQuery(
  workspaceId?: string,
  organizationId?: string
): Promise<InferenceProvidersResult> {
  "use cache: private"
  cacheLife("minutes")
  cacheTag(inferenceProvidersTag, `${inferenceProvidersTag}:${workspaceId ?? "organization"}`)

  const call = privateCall(workspaceId, organizationId)
  const { data, error } = await allPages(
    (query) => listInferenceProviders({ ...call, query }),
    (page) => page.providers
  )
  return error ? { error, providers: undefined } : { providers: data, error: undefined }
}
