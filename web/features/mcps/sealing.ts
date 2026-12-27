import type { FormState } from "@/data/types"
import type { SealedActions } from "@/features/credentials/use-sealed-submission"
import type { McpConnectionAuthLocation, McpConnectionEndpoint } from "@/lib/gateway/client"

export type McpServerSettings = {
  name: string
  endpoint: McpConnectionEndpoint
  location: McpConnectionAuthLocation
}

export type McpReplacement = {
  name: string
  /** ID of the credential that was in use when the person entered the new one. */
  expectedRevision: string
}

type Create = SealedActions<McpServerSettings>
type Replace = SealedActions<McpReplacement>

/** What a browser needs to encrypt MCP credentials for the organization's own cluster. */
export type McpSealing = {
  clusterName: string
  installationId: string
  prepareAction: Create["prepare"]
  submitAction: Create["submit"]
  prepareReplacementAction: Replace["prepare"]
  submitReplacementAction: (
    name: string,
    ...args: Parameters<Replace["submit"]>
  ) => ReturnType<Replace["submit"]>
  cancelAction: (state: FormState, formData: FormData) => Promise<FormState>
}

/** serverURL is the address the cluster stores: a lowercase host without the default port. */
export function serverURL(value: string) {
  return value.trim().replace(/^https:\/\/[^/?#]*/i, `https://${new URL(value.trim()).host}`)
}

/** Where the credential will be sent. The browser refuses to encrypt it for anywhere else. */
export function credentialDestination({ name, endpoint, location }: McpServerSettings) {
  const headers = Object.keys(endpoint.headers).length > 0 ? endpoint.headers : undefined
  return {
    headers,
    insecure_skip_verify: endpoint.insecure_skip_verify || undefined,
    location,
    name,
    url: serverURL(endpoint.url),
  }
}
