import type { FormState } from "@/data/types"
import type { SealedActions } from "@/features/credentials/use-sealed-submission"
import type {
  McpConnectionAuthLocation,
  McpConnectionEndpoint,
  McpConnectionOAuthAuth,
} from "@/lib/gateway/client"
import { defaultMcpAuthLocation, type McpFormValues } from "@/lib/validation/mcp"

export type McpServerSettings = {
  name: string
  endpoint: McpConnectionEndpoint
  location: McpConnectionAuthLocation
}

export type McpSignInSettings = Omit<McpServerSettings, "location"> & {
  auth: McpConnectionOAuthAuth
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

function headerLocation(name?: string, prefix?: string): McpConnectionAuthLocation {
  return name
    ? { header: { name, ...(prefix !== undefined && { prefix }) } }
    : defaultMcpAuthLocation
}

/** serverSettings is what the form says about the server and where a bearer token goes. */
export function serverSettings(values: McpFormValues): McpServerSettings {
  return {
    name: values.name,
    endpoint: {
      url: values.endpoint_url,
      timeout: values.endpoint_timeout,
      insecure_skip_verify: false,
      headers: Object.fromEntries(values.extra_headers.map(({ key, value }) => [key, value])),
    },
    location: headerLocation(
      values.bearer_location_header_name,
      values.bearer_location_header_prefix
    ),
  }
}

export function signInSettings(values: McpFormValues): McpSignInSettings {
  const { endpoint, name } = serverSettings(values)
  return {
    name,
    endpoint,
    auth: {
      issuer: values.oauth_issuer,
      authorization_endpoint: values.oauth_authorization_endpoint,
      token_endpoint: values.oauth_token_endpoint,
      registration_endpoint: values.oauth_registration_endpoint,
      resource: values.oauth_resource,
      scopes: values.oauth_scopes.length > 0 ? values.oauth_scopes : undefined,
      location: headerLocation(
        values.oauth_location_header_name,
        values.oauth_location_header_prefix
      ),
    },
  }
}
