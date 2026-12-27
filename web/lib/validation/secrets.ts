import { httpsURL } from "./https-url"
import * as z from "zod"
import { zSecretKey } from "@/lib/gateway/client/zod.gen"
import { parseHost, spansNonPublic, tenantHostError } from "./hosts"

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
  .refine((value) => !/[\r\n\0]/.test(value), "Secret value must be a single line")

const secretHost = (allowPrivate: boolean) =>
  z
    .string({ error: "Host is required" })
    .trim()
    .min(1, "Host is required")
    .max(253, "Host must be at most 253 characters")
    .transform((value, ctx) => parseSecretHost(value, allowPrivate, ctx))

export const secretHostSchema = secretHost(false)
/** Agents on a customer cluster can also send secrets to its private network. */
export const customerSecretHostSchema = secretHost(true)

const secretHostsInput = (host: typeof secretHostSchema) =>
  z
    .string({ error: "Hosts are required" })
    .transform((value) =>
      value
        .split(/[\n,]+/)
        .map((host) => host.trim())
        .filter(Boolean)
    )
    .pipe(
      z
        .array(host, { error: "Secret hosts must be a list" })
        .min(1, "At least one host is required")
        .max(100, "Use at most 100 hosts")
        .transform((hosts) => Array.from(new Set(hosts)).sort())
    )
const secretHostsInputSchema = secretHostsInput(secretHostSchema)

export const secretFormInputSchema = z.object({
  key: secretKeySchema,
  value: secretValueSchema,
  hosts: secretHostsInputSchema,
})

export const customerSecretFormInputSchema = secretFormInputSchema.extend({
  hosts: secretHostsInput(customerSecretHostSchema),
})

export const replaceSecretFormInputSchema = z.object({ value: secretValueSchema })

export const prepareSecretInputSchema = z.discriminatedUnion("purpose", [
  z.strictObject({
    purpose: z.literal("create"),
    key: secretKeySchema,
    hosts: z.array(customerSecretHostSchema).min(1).max(100),
  }),
  z.strictObject({
    purpose: z.literal("replace"),
    key: secretKeySchema,
    expected_revision: z.uuid(),
  }),
])

const endpointURLSchema = z
  .string({ error: "OAuth server is required" })
  .trim()
  .min(1, "OAuth server is required")
  .pipe(httpsURL("OAuth server", "OAuth server URL"))

function optionalText(label: string) {
  return z
    .string({ error: `${label} must be text` })
    .trim()
    .transform((value) => value || undefined)
}

function optionalHTTPSURL(label: string) {
  return optionalText(label).pipe(httpsURL(label).optional())
}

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

const oauthSecretFormInput = (hosts: typeof secretHostsInputSchema) =>
  z
    .object({
      key: secretKeySchema,
      endpoint_url: endpointURLSchema,
      hosts,
      provider: optionalText("Provider"),
      oauth_discovery_state: oauthDiscoveryStateSchema.default("idle"),
      client_id: optionalText("Client ID"),
      client_secret: optionalText("Client secret"),
      issuer: optionalHTTPSURL("Issuer"),
      authorization_endpoint: optionalHTTPSURL("Authorization endpoint"),
      token_endpoint: optionalHTTPSURL("Token endpoint"),
      registration_endpoint: optionalHTTPSURL("Registration endpoint"),
      resource: optionalHTTPSURL("Resource"),
      scopes: oauthSecretScopesSchema,
    })
    .superRefine((value, ctx) => {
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
      const needsClientCredentials =
        hasClientID ||
        hasClientSecret ||
        discoveryNeedsClientCredentials ||
        (providerNeedsClientCredentials && hasRequiredOAuthMetadata)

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

export const oauthSecretFormInputSchema = oauthSecretFormInput(secretHostsInputSchema)
export const customerOAuthSecretFormInputSchema = oauthSecretFormInput(
  secretHostsInput(customerSecretHostSchema)
)

function parseSecretHost(value: string, allowPrivate: boolean, ctx: z.RefinementCtx) {
  const host = parseHost(value, true)
  let message: string | undefined
  if (!host) {
    message = "Use a hostname, *.hostname, **.hostname, IP address, or CIDR range"
  } else if (allowPrivate && host.endsWith(".svc.cluster.local")) {
    // Agents reach these directly, not through the proxy that adds the secret.
    message = "Secrets cannot be sent to a service in the cluster"
  } else if (spansNonPublic(host)) {
    message = "Must not span private or reserved addresses"
  } else {
    message = tenantHostError(host, allowPrivate)
  }
  if (!host || message) {
    ctx.addIssue({ code: "custom", message })
    return z.NEVER
  }
  return host
}
