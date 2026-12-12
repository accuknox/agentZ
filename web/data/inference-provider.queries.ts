import "server-only"

import { gatewayQuery, gatewayPage } from "./gateway"
import { allPages } from "@/lib/gateway/call"
import type { Page } from "@/data/types"
import {
  listInferenceProviders,
  type Error as GatewayError,
  type InferenceProvider,
} from "@/lib/gateway/client"
import { inferenceProvidersTag } from "@/data/cache"

export type InferenceProvidersResult =
  | {
      providers: InferenceProvider[]
      error: undefined
    }
  | {
      providers: undefined
      error: GatewayError
    }

export type InferenceProvidersPageResult = Page<"providers", InferenceProvider>

export async function listInferenceProvidersPageCachedQuery(
  query: { limit: number; page_token?: string },
  workspaceId?: string
): Promise<InferenceProvidersPageResult> {
  "use cache: private"

  return gatewayPage(
    "providers",
    listInferenceProviders({ ...gatewayQuery(workspaceId, inferenceProvidersTag), query }),
    (data) => data.providers
  )
}

export async function listInferenceProvidersCachedQuery(
  workspaceId?: string
): Promise<InferenceProvidersResult> {
  "use cache: private"

  const call = gatewayQuery(workspaceId, inferenceProvidersTag)
  const { data, error } = await allPages(
    (query) => listInferenceProviders({ ...call, query: query }),
    (page) => page.providers
  )
  return error ? { error, providers: undefined } : { providers: data, error: undefined }
}
