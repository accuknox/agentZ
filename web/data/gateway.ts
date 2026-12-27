import "server-only"

import { updateTag } from "next/cache"
import type { z } from "zod"
import { serverCall, type ServerCall } from "@/lib/gateway/server-client"
import type { GatewayResult, Page } from "./types"

export { serverCall, privateCall } from "@/lib/gateway/server-client"

export function invalidForm(message: string, issues: z.core.$ZodIssue[]) {
  return {
    code: "INVALID_FORM",
    message,
    errors: issues.map(({ path, message }) => ({ field: path.join("."), message })),
  }
}

export async function gatewayAction<
  Input,
  Result extends GatewayResult<unknown>,
  Scope extends { workspaceId?: string; organizationId?: string; installationId?: string },
>(
  scope: Scope,
  schema: z.ZodType<Input>,
  input: unknown,
  message: string,
  tags: string[],
  execute: (call: ServerCall<Scope["workspaceId"]>, body: Input) => Promise<Result>
): Promise<GatewayResult<Extract<Result, { error: undefined }>["data"]>> {
  const parsed = schema.safeParse(input instanceof FormData ? Object.fromEntries(input) : input)
  if (!parsed.success) return { data: undefined, error: invalidForm(message, parsed.error.issues) }
  const { data, error } = await execute(
    serverCall<Scope["workspaceId"]>(scope.workspaceId, scope.organizationId, scope.installationId),
    parsed.data
  )
  if (error) return { data: undefined, error }
  for (const tag of tags) updateTag(tag)
  return { data: data as Extract<Result, { error: undefined }>["data"], error: undefined }
}

export async function gatewayPage<
  Key extends string,
  Result extends GatewayResult<{ next_page_token: string }>,
  Item,
>(
  key: Key,
  request: Promise<Result>,
  items: (data: NonNullable<Result["data"]>) => Item[]
): Promise<Page<Key, Item>> {
  const { data, error } = await request
  if (error) return { error } as Page<Key, Item>
  return { [key]: items(data), nextPageToken: data.next_page_token, error: undefined } as Page<
    Key,
    Item
  >
}
