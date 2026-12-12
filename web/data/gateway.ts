import "server-only"

import { cacheLife, cacheTag, updateTag } from "next/cache"
import type { z } from "zod"
import { privateGatewayAuthToken } from "@/lib/gateway/auth"
import { getGatewayServerClient } from "@/lib/gateway/server-client"
import type { GatewayResult, Page } from "./types"

type ServerCall<Scope> = {
  client: ReturnType<typeof getGatewayServerClient>
  headers: Scope extends string ? { "X-AgentZ-Workspace-ID": string } : undefined
}
export function serverCall<Scope extends string | undefined>(workspaceId: Scope): ServerCall<Scope>
export function serverCall(workspaceId?: string) {
  return {
    client: getGatewayServerClient(workspaceId),
    headers: workspaceId ? { "X-AgentZ-Workspace-ID": workspaceId } : undefined,
  }
}

/** privateCall is serverCall for "use cache: private" scopes; see getPrivateOrganizationSession. */
export function privateCall<Scope extends string | undefined>(workspaceId: Scope) {
  return { ...serverCall(workspaceId), auth: () => privateGatewayAuthToken(workspaceId) }
}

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
  Scope extends { workspaceId?: string },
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
    serverCall<Scope["workspaceId"]>(scope.workspaceId),
    parsed.data
  )
  if (error) return { data: undefined, error }
  for (const tag of tags) updateTag(tag)
  return { data: data as Extract<Result, { error: undefined }>["data"], error: undefined }
}

export function gatewayQuery<Scope extends string | undefined>(
  workspaceId: Scope,
  tag: string,
  lifetime: "minutes" | "hours" = "minutes",
  scopedTag = `${tag}:${workspaceId ?? "organization"}`
) {
  if (lifetime === "hours") cacheLife("hours")
  else cacheLife("minutes")
  cacheTag(tag, scopedTag)
  return privateCall(workspaceId)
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
