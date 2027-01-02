import type { ServerCall, TargetHeaders } from "@/lib/gateway/server-client"
import { gatewayAuthenticatedFetch } from "@/lib/gateway/browser-runtime"
import type { GatewayResult } from "@/data/types"

/** GatewayCall selects the server client or a scoped browser request. */
export type GatewayCall = BrowserCall | ServerCall<string | undefined>

type BrowserCall = {
  client?: never
  fetch?: typeof fetch
  headers?: { "X-AgentZ-Workspace-ID": string } | TargetHeaders
  signal?: AbortSignal
}

export type GatewayScope = {
  organizationId: string
  workspaceId?: string
  /** The customer cluster that holds an organization resource. Unset for Hosted. */
  installationId?: string
}

/** Pin credential refreshes to the page organization, including SSE retries. */
export function browserCall(
  workspaceId: string,
  signal?: AbortSignal
): BrowserCall & { headers: { "X-AgentZ-Workspace-ID": string } }
export function browserCall(
  scope: string | GatewayScope | undefined,
  signal?: AbortSignal
): BrowserCall
export function browserCall(
  scope: string | GatewayScope | undefined,
  signal?: AbortSignal
): BrowserCall {
  const { workspaceId, organizationId, installationId } =
    typeof scope === "object" ? scope : { workspaceId: scope }
  const call: BrowserCall = { headers: scopeHeaders(workspaceId, installationId), signal }
  if (organizationId !== undefined) {
    call.fetch = (input, init) => gatewayAuthenticatedFetch(input, init, organizationId)
  }
  return call
}

/** A workspace always runs where it was placed, so only organization calls name a cluster. */
export function scopeHeaders(workspaceId?: string, installationId?: string) {
  if (workspaceId) return { "X-AgentZ-Workspace-ID": workspaceId }
  return installationId ? { "X-AgentZ-Installation-ID": installationId } : undefined
}

/** unwrap turns a gateway result into the value or the error TanStack Query expects. */
export async function unwrap<T>(result: Promise<GatewayResult<T>>): Promise<T> {
  const { data, error } = await result
  if (error) throw error
  return data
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
