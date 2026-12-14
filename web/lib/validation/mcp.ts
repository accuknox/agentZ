import { httpsURL } from "./https-url"
import * as z from "zod"
import type { JsonObject, McpConnectionAuthLocation } from "@/lib/gateway/client"
import { zMcpConnectionName, zMcpConnectionOAuthCredentials } from "@/lib/gateway/client/zod.gen"

const reservedHeaderNames = new Set([
  "authorization",
  "proxy-authorization",
  "host",
  "content-length",
])

function optionalText(error: string) {
  return z
    .string({ error })
    .optional()
    .transform((value) => value?.trim() || undefined)
}

const optionalHTTPSURLSchema = optionalText("URL must be text").pipe(httpsURL("URL").optional())
const oauthScopesInputSchema = z
  .string({ error: "OAuth scopes must be text" })
  .optional()
  .transform((value) => value ?? "")
  .transform((value) =>
    value
      .split(/[\n,\s]+/)
      .map((scope) => scope.trim())
      .filter(Boolean)
  )

export const defaultMcpAuthLocation = {
  header: {
    name: "Authorization",
    prefix: "Bearer",
  },
} satisfies McpConnectionAuthLocation

const formSchema = z.object({
  name: z
    .string({
      error: "MCP name is required",
    })
    .trim()
    .min(1, "Name is required")
    .max(128, "Name must be at most 128 characters"),
  endpoint_url: z
    .string({ error: "MCP server URL is required" })
    .trim()
    .min(1, "MCP server URL is required")
    .pipe(httpsURL("MCP server URL")),
  endpoint_timeout: optionalText("Endpoint timeout must be text"),
  extra_headers: z.array(
    z.object({
      key: z.string({ error: "Header key must be text" }).trim(),
      value: z.string({ error: "Header value must be text" }).trim(),
    }),
    { error: "Extra headers must be a list" }
  ),
  auth_mode: z.enum(["oauth", "bearer", "none"], { error: "Select an authentication mode" }),
  oauth_discovery_state: z
    .enum(["idle", "discovering", "success", "manual"], {
      error: "OAuth discovery state is invalid",
    })
    .default("idle"),
  bearer_token: optionalText("Bearer token must be text"),
  oauth_scopes: oauthScopesInputSchema,
  oauth_client_id: optionalText("Client ID must be text"),
  oauth_client_secret: optionalText("Client secret must be text"),
  oauth_issuer: optionalHTTPSURLSchema,
  oauth_authorization_endpoint: optionalHTTPSURLSchema,
  oauth_token_endpoint: optionalHTTPSURLSchema,
  oauth_registration_endpoint: optionalHTTPSURLSchema,
  oauth_resource: optionalHTTPSURLSchema,
  oauth_location_header_name: optionalText("OAuth header name must be text"),
  oauth_location_header_prefix: optionalText("OAuth header prefix must be text"),
  bearer_location_header_name: optionalText("Bearer header name must be text"),
  bearer_location_header_prefix: optionalText("Bearer header prefix must be text"),
})

export type McpFormInput = z.input<typeof formSchema>
export type McpFormValues = z.output<typeof formSchema>

function checkAuthLocation(
  ctx: z.RefinementCtx,
  kind: "bearer" | "oauth",
  name: string | undefined,
  prefix: string | undefined
) {
  if (name || prefix === undefined) return
  ctx.addIssue({
    code: "custom",
    path: [`${kind}_location_header_name`],
    message: "Header name is required when a prefix is set",
  })
}

export const mcpFormSchema = formSchema.superRefine((value, ctx) => {
  if (value.name) {
    const parsedName = zMcpConnectionName.safeParse(value.name)
    if (!parsedName.success) {
      for (const issue of parsedName.error.issues) {
        ctx.addIssue({
          code: "custom",
          path: ["name"],
          message: issue.message,
        })
      }
    }
  }

  for (const [index, header] of value.extra_headers.entries()) {
    if (!header.key) {
      ctx.addIssue({
        code: "custom",
        path: ["extra_headers", index, "key"],
        message: "Header key is required",
      })
    }
    if (!header.value) {
      ctx.addIssue({
        code: "custom",
        path: ["extra_headers", index, "value"],
        message: "Header value is required",
      })
    }
    if (header.key && header.value && reservedHeaderNames.has(header.key.toLowerCase())) {
      ctx.addIssue({
        code: "custom",
        path: ["extra_headers", index, "key"],
        message: `Header "${header.key}" is reserved`,
      })
    }
  }

  if (value.auth_mode === "none") return

  if (value.auth_mode === "bearer") {
    if (!value.bearer_token) {
      ctx.addIssue({
        code: "custom",
        path: ["bearer_token"],
        message: "Token is required",
      })
    }

    checkAuthLocation(
      ctx,
      "bearer",
      value.bearer_location_header_name,
      value.bearer_location_header_prefix
    )
    return
  }

  const hasClientId = Boolean(value.oauth_client_id)
  const hasClientSecret = Boolean(value.oauth_client_secret)
  const hasRegistrationEndpoint = Boolean(value.oauth_registration_endpoint)
  const needsManualFields = value.oauth_discovery_state === "manual"
  const discoveryNeedsClientCredentials =
    value.oauth_discovery_state === "success" && !hasRegistrationEndpoint
  const needsClientCredentials = hasClientId || hasClientSecret || discoveryNeedsClientCredentials

  if (needsClientCredentials && !hasClientId) {
    ctx.addIssue({
      code: "custom",
      path: ["oauth_client_id"],
      message: "Client ID is required",
    })
  }

  if (needsClientCredentials && !hasClientSecret) {
    ctx.addIssue({
      code: "custom",
      path: ["oauth_client_secret"],
      message: "Client secret is required",
    })
  }

  if (needsManualFields || value.oauth_discovery_state === "success") {
    if (!value.oauth_issuer) {
      ctx.addIssue({
        code: "custom",
        path: ["oauth_issuer"],
        message: "Issuer is required",
      })
    }
    if (!value.oauth_authorization_endpoint) {
      ctx.addIssue({
        code: "custom",
        path: ["oauth_authorization_endpoint"],
        message: "Authorization endpoint is required",
      })
    }
    if (!value.oauth_token_endpoint) {
      ctx.addIssue({
        code: "custom",
        path: ["oauth_token_endpoint"],
        message: "Token endpoint is required",
      })
    }
  }

  if (needsManualFields && !hasClientId && !hasClientSecret && !hasRegistrationEndpoint) {
    ctx.addIssue({
      code: "custom",
      path: ["oauth_registration_endpoint"],
      message: "Registration endpoint is required",
    })
  }

  checkAuthLocation(
    ctx,
    "oauth",
    value.oauth_location_header_name,
    value.oauth_location_header_prefix
  )
})

function authLocationFromInputs(
  name?: string,
  prefix?: string
): McpConnectionAuthLocation | undefined {
  if (!name) return undefined
  return { header: { name, ...(prefix !== undefined && { prefix }) } }
}

export type ParsedMcpForm = {
  name: string
  endpoint: {
    url: string
    timeout?: string
    insecure_skip_verify: boolean
    headers: Record<string, string>
  }
  authMode: McpFormValues["auth_mode"]
  bearerToken?: string
  bearerLocation?: McpConnectionAuthLocation
  oauth: {
    issuer?: string
    authorizationEndpoint?: string
    tokenEndpoint?: string
    registrationEndpoint?: string
    resource?: string
    scopes?: string[]
    location?: McpConnectionAuthLocation
    clientId?: string
    clientSecret?: string
  }
}

export function parseMcpForm(values: McpFormValues): ParsedMcpForm {
  const headers = Object.fromEntries(
    values.extra_headers
      .filter((header) => header.key && header.value)
      .map<[string, string]>((header) => [header.key, header.value])
  )

  return {
    name: zMcpConnectionName.parse(values.name),
    endpoint: {
      url: values.endpoint_url,
      timeout: values.endpoint_timeout,
      insecure_skip_verify: false,
      headers,
    },
    authMode: values.auth_mode,
    bearerToken: values.bearer_token,
    bearerLocation: authLocationFromInputs(
      values.bearer_location_header_name,
      values.bearer_location_header_prefix
    ),
    oauth: {
      issuer: values.oauth_issuer,
      authorizationEndpoint: values.oauth_authorization_endpoint,
      tokenEndpoint: values.oauth_token_endpoint,
      registrationEndpoint: values.oauth_registration_endpoint,
      resource: values.oauth_resource,
      scopes: values.oauth_scopes.length > 0 ? values.oauth_scopes : undefined,
      location: authLocationFromInputs(
        values.oauth_location_header_name,
        values.oauth_location_header_prefix
      ),
      clientId: values.oauth_client_id,
      clientSecret: values.oauth_client_secret,
    },
  }
}

export function oauthCredentialsFromTokens(input: {
  clientId?: string
  clientSecret?: string
  accessToken?: string
  refreshToken?: string
  expiresAt?: string
  tokenType?: string
  scopes?: string[]
  registration?: JsonObject
}) {
  return zMcpConnectionOAuthCredentials.parse({
    client_id: input.clientId,
    client_secret: input.clientSecret,
    access_token: input.accessToken,
    refresh_token: input.refreshToken,
    expires_at: input.expiresAt,
    token_type: input.tokenType,
    scopes: input.scopes,
    registration: input.registration,
  })
}
