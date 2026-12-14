import { httpsURL } from "./https-url"
import * as z from "zod"
import { zSecretKey } from "@/lib/gateway/client/zod.gen"
import { parseHost, tenantHostError } from "./hosts"

export const secretKeySchema = z
  .string({ error: "Secret name is required" })
  .trim()
  .min(1, "Secret name is required")
  .max(128, "Secret name must be at most 128 characters")
  .regex(
    /^[A-Za-z_][A-Za-z0-9_]*$/,
    "Use letters, numbers, and underscores. Start with a letter or underscore"
  )
  .pipe(zSecretKey)

const secretValueSchema = z
  .string({ error: "Secret value is required" })
  .trim()
  .min(1, "Secret value is required")
  .max(49152, "Secret value must be at most 48 KB")

export const secretHostSchema = z
  .string({ error: "Host is required" })
  .trim()
  .min(1, "Host is required")
  .max(253, "Host must be at most 253 characters")
  .transform(parseSecretHost)

const secretHostsInputSchema = z
  .string({ error: "Hosts are required" })
  .transform((value) =>
    value
      .split(/[\n,]+/)
      .map((host) => host.trim())
      .filter(Boolean)
  )
  .pipe(
    z
      .array(secretHostSchema, { error: "Secret hosts must be a list" })
      .min(1, "At least one host is required")
      .max(100, "Use at most 100 hosts")
      .transform((hosts) => Array.from(new Set(hosts)).sort())
  )

export const secretFormInputSchema = z.object({
  key: secretKeySchema,
  value: secretValueSchema,
  hosts: secretHostsInputSchema,
})

// URL checks must abort before credential refinements construct a URL.
const httpsURLSchema = httpsURL("OAuth server", "OAuth server URL")
const endpointURLSchema = z
  .string({ error: "OAuth server is required" })
  .trim()
  .min(1, "OAuth server is required")
  .pipe(httpsURLSchema)

function fieldHTTPSURLSchema(label: string) {
  return z
    .string({ error: `${label} must be text` })
    .trim()
    .transform((value) => value || undefined)
    .pipe(httpsURL(label).optional())
}

const oauthEndpointURLsSchema = {
  issuer: fieldHTTPSURLSchema("Issuer"),
  authorization_endpoint: fieldHTTPSURLSchema("Authorization endpoint"),
  token_endpoint: fieldHTTPSURLSchema("Token endpoint"),
  registration_endpoint: fieldHTTPSURLSchema("Registration endpoint"),
  resource: fieldHTTPSURLSchema("Resource"),
}

const oauthClientIDSchema = z
  .string({ error: "Client ID must be text" })
  .trim()
  .transform((value) => value || undefined)

const oauthClientSecretSchema = z
  .string({ error: "Client secret must be text" })
  .trim()
  .transform((value) => value || undefined)

const oauthProviderSchema = z
  .string({ error: "Provider must be text" })
  .trim()
  .transform((value) => value || undefined)

const oauthDiscoveryStateSchema = z.enum(["idle", "discovering", "success", "manual"], {
  error: "OAuth discovery state is invalid",
})

const oauthSecretScopesSchema = z
  .string({ error: "Scopes must be text" })
  .trim()
  .min(1, "At least one scope is required")
  .transform((value) =>
    value
      .split(/\r?\n+/)
      .map((scope) => scope.trim())
      .filter(Boolean)
  )

const oauthSecretFormBaseSchema = z.object({
  key: secretKeySchema,
  endpoint_url: endpointURLSchema,
  hosts: secretHostsInputSchema,
  provider: oauthProviderSchema,
  oauth_discovery_state: oauthDiscoveryStateSchema.default("idle"),
  client_id: oauthClientIDSchema,
  client_secret: oauthClientSecretSchema,
  issuer: oauthEndpointURLsSchema.issuer,
  authorization_endpoint: oauthEndpointURLsSchema.authorization_endpoint,
  token_endpoint: oauthEndpointURLsSchema.token_endpoint,
  registration_endpoint: oauthEndpointURLsSchema.registration_endpoint,
  resource: oauthEndpointURLsSchema.resource,
  scopes: oauthSecretScopesSchema,
})

export const oauthSecretFormInputSchema = oauthSecretFormBaseSchema.superRefine((value, ctx) => {
  const hasClientID = Boolean(value.client_id)
  const hasClientSecret = Boolean(value.client_secret)
  const hasRegistrationEndpoint = Boolean(value.registration_endpoint)
  const hasEndpointURL = endpointURLSchema.safeParse(value.endpoint_url).success
  const hasRequiredOAuthMetadata = Boolean(
    value.issuer && value.authorization_endpoint && value.token_endpoint
  )
  const needsManualFields =
    value.oauth_discovery_state === "manual" ||
    (value.oauth_discovery_state === "idle" && hasEndpointURL)
  const needsOAuthMetadata = needsManualFields || value.oauth_discovery_state === "success"
  const discoveryNeedsClientCredentials =
    value.oauth_discovery_state === "success" && !hasRegistrationEndpoint
  const providerNeedsClientCredentials = value.provider === "gws" && !hasRegistrationEndpoint
  const needsClientCredentials = Boolean(
    hasClientID ||
    hasClientSecret ||
    discoveryNeedsClientCredentials ||
    (providerNeedsClientCredentials && hasRequiredOAuthMetadata)
  )

  if (value.oauth_discovery_state === "discovering") {
    ctx.addIssue({
      code: "custom",
      path: ["endpoint_url"],
      message: "OAuth discovery is still running.",
    })
  }

  if (needsClientCredentials && !hasClientID) {
    ctx.addIssue({
      code: "custom",
      path: ["client_id"],
      message: "Client ID is required.",
    })
  }

  if (needsClientCredentials && !hasClientSecret) {
    ctx.addIssue({
      code: "custom",
      path: ["client_secret"],
      message: "Client secret is required.",
    })
  }

  if (needsOAuthMetadata) {
    if (!value.issuer) {
      ctx.addIssue({
        code: "custom",
        path: ["issuer"],
        message: "Issuer is required.",
      })
    }
    if (!value.authorization_endpoint) {
      ctx.addIssue({
        code: "custom",
        path: ["authorization_endpoint"],
        message: "Authorization endpoint is required.",
      })
    }
    if (!value.token_endpoint) {
      ctx.addIssue({
        code: "custom",
        path: ["token_endpoint"],
        message: "Token endpoint is required.",
      })
    }
  }

  if (
    needsManualFields &&
    !providerNeedsClientCredentials &&
    !hasClientID &&
    !hasClientSecret &&
    !hasRegistrationEndpoint
  ) {
    ctx.addIssue({
      code: "custom",
      path: ["registration_endpoint"],
      message: "Registration endpoint is required.",
    })
  }
})

/*
 * Keep the field-specific schemas close to the form schema. The gateway Zod
 * stubs still own the final wire-format constraints through .pipe(...).
 */

function parseSecretHost(value: string, ctx: z.RefinementCtx) {
  const host = parseHost(value, true)
  const message = host
    ? tenantHostError(host)
    : "Use a hostname, *.hostname, **.hostname, IP address, or CIDR range"
  if (!host || message) {
    ctx.addIssue({ code: "custom", message })
    return z.NEVER
  }
  return host
}
