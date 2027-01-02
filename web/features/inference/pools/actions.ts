"use server"

import "server-only"
import { gatewayAction } from "@/data/gateway"

import { revalidatePath } from "next/cache"
import {
  createInferencePool,
  deleteInferencePool,
  updateInferencePool,
  type Error as GatewayError,
  type InferencePool,
  type InferencePoolWrite,
} from "@/lib/gateway/client"
import {
  zCreateInferencePoolRequest,
  zInferencePoolName,
  zUpdateInferencePoolRequest,
} from "@/lib/gateway/client/zod.gen"
import { inferencePoolsTag, inferenceProvidersTag, sandboxesTag } from "@/data/cache"

type SaveInferencePoolInput =
  | { poolName: string; resourceVersion: string; pool: InferencePoolWrite }
  | { poolName?: undefined; resourceVersion?: undefined; pool: InferencePoolWrite }

export type InferencePoolActionScope = { basePath: string; workspaceId: string }

export async function saveInferencePoolAction(
  scope: InferencePoolActionScope,
  input: SaveInferencePoolInput,
  operation: string
): Promise<{ pool?: InferencePool; error?: GatewayError }> {
  const message = "Pool configuration is invalid"
  if (input.poolName !== undefined && !zInferencePoolName.safeParse(input.poolName).success)
    return { error: { code: "INVALID_FORM", message } }
  const result =
    input.poolName === undefined
      ? await gatewayAction(
          scope,
          zCreateInferencePoolRequest,
          input.pool,
          message,
          poolTags,
          (call, body) =>
            createInferencePool({
              ...call,
              headers: { ...call.headers, "Idempotency-Key": operation },
              body,
            })
        )
      : await gatewayAction(
          scope,
          zUpdateInferencePoolRequest,
          { resource_version: input.resourceVersion, pool: input.pool },
          message,
          poolTags,
          (call, body) =>
            updateInferencePool({
              ...call,
              headers: { ...call.headers, "Idempotency-Key": operation },
              path: { poolName: input.poolName },
              body,
            })
        )
  if (result.error) return { error: result.error }
  refreshPoolRoutes(scope)
  return { pool: result.data }
}
const poolTags = [inferencePoolsTag, inferenceProvidersTag, sandboxesTag]
function refreshPoolRoutes(scope: InferencePoolActionScope) {
  revalidatePath(`${scope.basePath}/sandboxes/new`)
  revalidatePath(
    "/(scoped)/orgs/[orgSlug]/workspaces/[workspaceSlug]/sandboxes/update/[name]",
    "page"
  )
}
export async function deleteInferencePoolAction(
  scope: InferencePoolActionScope,
  name: string,
  revision: string,
  operation: string
): Promise<{ error?: GatewayError }> {
  const { error } = await gatewayAction(
    scope,
    zInferencePoolName,
    name,
    "Invalid Pool ID",
    poolTags,
    (call, poolName) =>
      deleteInferencePool({
        ...call,
        headers: { ...call.headers, "Idempotency-Key": operation, "If-Match": revision },
        path: { poolName },
      })
  )
  if (!error) refreshPoolRoutes(scope)
  return { error }
}
