import type { Client } from "@/lib/gateway/client/client"
import type { GatewayResult } from "@/data/types"

/** GatewayCall selects the server client, or the browser client scoped by header. */
export type GatewayCall = {
  client?: Client
  headers?: Record<string, string>
  signal?: AbortSignal
}

/** browserCall scopes a browser-direct gateway read to one workspace. */
export function browserCall(
  workspaceId: string,
  signal?: AbortSignal
): { headers: { "X-AgentZ-Workspace-ID": string }; signal?: AbortSignal }
export function browserCall(workspaceId: string | undefined, signal?: AbortSignal): GatewayCall
export function browserCall(workspaceId: string | undefined, signal?: AbortSignal): GatewayCall {
  return { headers: workspaceId ? { "X-AgentZ-Workspace-ID": workspaceId } : undefined, signal }
}

/** unwrap turns a gateway result into the value or the error TanStack Query expects. */
export async function unwrap<T>(result: Promise<GatewayResult<T>>): Promise<T> {
  const { data, error } = await result
  if (error) throw error
  return data as T
}

export async function allPages<Result extends GatewayResult<{ next_page_token: string }>, Item>(
  load: (query: { limit: number; page_token?: string }) => Promise<Result>,
  items: (page: NonNullable<Result["data"]>) => Item[]
): Promise<GatewayResult<Item[]>> {
  const rows: Item[] = []
  let page_token: string | undefined
  do {
    const { data, error } = await load({ limit: 200, page_token })
    if (error) return { error, data: undefined }
    rows.push(...items(data))
    page_token = data.next_page_token
  } while (page_token)
  return { data: rows, error: undefined }
}
