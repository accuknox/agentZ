import {
  type InferenceProviderCatalogEntry,
  type InferenceProvider,
  type InferenceProviderKind,
  type InferenceProviderWriteDiscriminatorWritable,
} from "@/lib/gateway/client"

import { type FieldPath } from "react-hook-form"
import * as z from "zod"

import {
  zInferenceModel,
  zInferenceModelCapabilities,
  zInferenceModelLimits,
  zInferenceModelModalities,
  zInferenceProviderFormats,
} from "@/lib/gateway/client/zod.gen"
import { inferenceModelInput } from "@/lib/validation/inference"

const gatewayControlledHeaders = new Set([
  "connection",
  "content-encoding",
  "content-length",
  "content-type",
  "cookie",
  "forwarded",
  "host",
  "keep-alive",
  "proxy-authenticate",
  "proxy-authorization",
  "proxy-connection",
  "set-cookie",
  "te",
  "trailer",
  "transfer-encoding",
  "upgrade",
  "x-forwarded-for",
  "x-forwarded-host",
  "x-forwarded-proto",
])

const credentialHeaders = new Set([
  "api-key",
  "authorization",
  "x-amz-security-token",
  "x-api-key",
  "x-goog-api-key",
])

const providerFields = {
  catalog_provider: z
    .string({ error: "Provider is required" })
    .min(1, { error: "Select a provider" })
    .max(128, { error: "Provider ID must be at most 128 characters" }),
  display_name: z
    .string({ error: "Display name is required" })
    .min(1, { error: "Display name is required" })
    .max(128, { error: "Display name must be at most 128 characters" }),
  models: z
    .array(inferenceModelInput, { error: "Models must be a list" })
    .min(1, { error: "Select at least one model" })
    .max(500, { error: "Select at most 500 models" }),
}

const overrideSchema = z
  .object({
    base_url: z
      .url({ error: "Enter a valid base URL" })
      .max(2048, { error: "Base URL must be at most 2,048 characters" })
      .optional(),
    allow_private_endpoint: z
      .boolean({ error: "Choose whether private endpoints are allowed" })
      .default(false),
    skip_tls_verify: z
      .boolean({ error: "Choose whether TLS verification is required" })
      .default(false),
  })
  .overwrite((config) => {
    if (config.base_url?.toLowerCase().startsWith("http:")) config.skip_tls_verify = false
    return config
  })

function credential(label: string) {
  return z
    .string({ error: label + " must be text" })
    .max(49152, { error: label + " must be at most 48 KB" })
    .optional()
}
const apiKeyCredentialsSchema = z.object({
  api_key: credential("API key"),
})

const serviceAccountDocumentSchema = z.object({
  type: z.literal("service_account", {
    error: 'Service account JSON must set type to "service_account"',
  }),
  project_id: z
    .string({ error: "Service account JSON must include a project_id" })
    .min(1, { error: "Service account JSON must include a project_id" }),
  private_key: z
    .string({ error: "Service account JSON must include a private_key" })
    .min(1, { error: "Service account JSON must include a private_key" }),
  client_email: z
    .string({ error: "Service account JSON must include a client_email" })
    .min(1, { error: "Service account JSON must include a client_email" }),
  token_uri: z
    .string({ error: "Service account JSON must include a token_uri" })
    .min(1, { error: "Service account JSON must include a token_uri" }),
})

const googleCredentialTypeSchema = z.object({
  type: z.string({ error: "Google credential JSON must include a type" }),
})

const serviceAccountJSONSchema = z
  .string({ error: "Service account JSON must be text" })
  .max(49152, { error: "Service account JSON must be at most 48 KB" })
  .superRefine((document, ctx) => {
    if (!document.trim()) {
      return
    }
    let json: unknown
    try {
      json = JSON.parse(document)
    } catch {
      ctx.addIssue({
        code: "custom",
        message: "Service account JSON must be valid JSON",
      })
      return
    }
    const credentialType = googleCredentialTypeSchema.safeParse(json)
    if (credentialType.success && credentialType.data.type === "authorized_user") {
      ctx.addIssue({
        code: "custom",
        message:
          "This is an authorized-user OAuth credential. Upload a service-account key JSON instead.",
      })
      return
    }
    const parsed = serviceAccountDocumentSchema.safeParse(json)
    if (parsed.success) {
      return
    }
    for (const issue of parsed.error.issues) {
      ctx.addIssue({
        code: "custom",
        message: issue.message,
      })
    }
  })
  .optional()

const compatibleProviderConfigSchema = overrideSchema.safeExtend({
  base_url: z
    .url({ error: "Enter a valid provider base URL" })
    .max(2048, { error: "Provider base URL must be at most 2,048 characters" }),
  path: z
    .string({ error: "Provider path must be text" })
    .max(1024, { error: "Provider path must be at most 1,024 characters" })
    .regex(/^\/[^?#]*$/, {
      error: "Provider path must start with / and cannot include a query or fragment",
    })
    .optional(),
  path_prefix: z
    .string({ error: "Provider path prefix must be text" })
    .max(1024, { error: "Provider path prefix must be at most 1,024 characters" })
    .regex(/^\/[^?#]*$/, {
      error: "Provider path prefix must start with / and cannot include a query or fragment",
    })
    .optional(),
  formats: zInferenceProviderFormats.optional(),
  auth_mode: z.enum(["None", "APIKey"], {
    error: "Choose API-key authentication or no authentication",
  }),
  auth_header: z
    .string({ error: "Authentication header must be text" })
    .min(1, { error: "Enter the authentication header name" })
    .max(128, { error: "Authentication header must be at most 128 characters" })
    .regex(/^[a-z0-9!#$%&'*+.^_|~-]+$/, {
      error: "Enter a valid lowercase HTTP header name",
    })
    .optional(),
  auth_prefix: z
    .string({ error: "Authentication prefix must be text" })
    .max(128, { error: "Authentication prefix must be at most 128 characters" })
    .optional(),
  headers: z
    .array(
      z.object({
        name: z
          .string({ error: "Header name is required" })
          .min(1, { error: "Enter a header name" })
          .max(128, { error: "Header name must be at most 128 characters" })
          .regex(/^[a-z0-9!#$%&'*+.^_|~-]+$/, {
            error: "Enter a valid lowercase HTTP header name",
          }),
        value: z
          .string({ error: "Header value is required" })
          .min(1, { error: "Enter a header value" })
          .max(1024, { error: "Header value must be at most 1,024 characters" }),
      }),
      { error: "Static headers must be a list of names and values" }
    )
    .max(32, { error: "Add no more than 32 static headers" })
    .optional(),
})

export const providerServerErrorFields = new Map<
  string,
  FieldPath<InferenceProviderWriteDiscriminatorWritable>
>([
  ["display_name", "display_name"],
  ["catalog_provider", "catalog_provider"],
  ["kind", "catalog_provider"],
  ["vertex_ai", "vertex_ai.project"],
  ["vertex_ai.project", "vertex_ai.project"],
  ["vertex_ai.region", "vertex_ai.region"],
  ["bedrock", "bedrock.region"],
  ["bedrock.region", "bedrock.region"],
  ["bedrock.auth_mode", "bedrock.auth_mode"],
  ["azure", "azure.resource_name"],
  ["azure.resource_name", "azure.resource_name"],
  ["azure.project", "azure.project"],
  ["azure.api_version", "azure.api_version"],
  ["azure.auth_mode", "azure.auth_mode"],
  ["credentials.api_key", "credentials.api_key"],
  ["credentials.service_account_json", "credentials.service_account_json"],
  ["credentials.access_key", "credentials.access_key"],
  ["credentials.secret_key", "credentials.secret_key"],
  ["credentials.session_token", "credentials.session_token"],
  ["credentials.bearer_token", "credentials.bearer_token"],
  ["credentials.client_id", "credentials.client_id"],
  ["credentials.tenant_id", "credentials.tenant_id"],
  ["credentials.client_secret", "credentials.client_secret"],
  ["openai_compatible", "openai_compatible.base_url"],
  ["anthropic_compatible", "anthropic_compatible.base_url"],
])

export const providerServerErrorPathSchema = z
  .union([
    z.literal("models"),
    z.templateLiteral([z.enum(["openai", "anthropic", "gemini"]), ".", overrideSchema.keyof()]),
    z.templateLiteral([
      z.enum(["openai_compatible", "anthropic_compatible"]),
      ".",
      compatibleProviderConfigSchema.keyof(),
    ]),
    z.templateLiteral([
      "models.",
      z.int(),
      z.union([
        z.literal(""),
        z.templateLiteral([".", zInferenceModel.keyof()]),
        z.templateLiteral([".capabilities.", zInferenceModelCapabilities.keyof()]),
        z.templateLiteral([".limits.", zInferenceModelLimits.keyof()]),
        z.templateLiteral([
          ".modalities.",
          zInferenceModelModalities.keyof(),
          z.union([z.literal(""), z.templateLiteral([".", z.int()])]),
        ]),
      ]),
    ]),
    z.templateLiteral([
      z.enum(["openai_compatible", "anthropic_compatible"]),
      ".headers.",
      z.int(),
      z.enum(["", ".name", ".value"]),
    ]),
  ])
  .refine((path) => !path.includes(".-"))

const providerFormSchema = z
  .discriminatedUnion(
    "kind",
    [
      z.object({
        ...providerFields,
        kind: z.literal("OpenAI", { error: "Select OpenAI as the provider kind" }),
        openai: overrideSchema,
        credentials: apiKeyCredentialsSchema,
      }),
      z.object({
        ...providerFields,
        catalog_provider: z.literal("openai", {
          error: "Select OpenAI Codex from the provider list",
        }),
        kind: z.literal("OpenAICodex", { error: "Select OpenAI Codex as the provider kind" }),
      }),
      z.object({
        ...providerFields,
        catalog_provider: z.literal("anthropic", {
          error: "Select Claude subscription from the provider list",
        }),
        kind: z.literal("ClaudeSubscription", {
          error: "Select Claude subscription as the provider kind",
        }),
      }),
      z.object({
        ...providerFields,
        kind: z.literal("Anthropic", { error: "Select Anthropic as the provider kind" }),
        anthropic: overrideSchema,
        credentials: apiKeyCredentialsSchema,
      }),
      z.object({
        ...providerFields,
        kind: z.literal("Gemini", { error: "Select Gemini as the provider kind" }),
        gemini: overrideSchema,
        credentials: apiKeyCredentialsSchema,
      }),
      z.object({
        ...providerFields,
        kind: z.literal("VertexAI", { error: "Select Vertex AI as the provider kind" }),
        vertex_ai: z.object({
          project: z
            .string({ error: "Project is required" })
            .min(1, { error: "Project is required" })
            .max(128, { error: "Project must be at most 128 characters" }),
          region: z
            .string({ error: "Region is required" })
            .min(1, { error: "Region is required" })
            .max(64, { error: "Region must be at most 64 characters" }),
        }),
        credentials: z.object({
          service_account_json: serviceAccountJSONSchema,
        }),
      }),
      z.object({
        ...providerFields,
        kind: z.literal("Bedrock", { error: "Select Bedrock as the provider kind" }),
        bedrock: z.object({
          auth_mode: z.enum(["AccessKey", "BearerToken"], {
            error: "Select access-key or bearer-token authentication",
          }),
          region: z
            .string({ error: "Region is required" })
            .min(1, { error: "Region is required" })
            .max(63, { error: "Region must be at most 63 characters" })
            .regex(/^[a-z]{2}(-gov)?-[a-z]+-[0-9]+$/, {
              error: "Enter a valid AWS region such as us-east-1",
            }),
        }),
        credentials: z.object({
          access_key: credential("Access key"),
          secret_key: credential("Secret key"),
          session_token: credential("Session token"),
          bearer_token: credential("Bearer token"),
        }),
      }),
      z.object({
        ...providerFields,
        kind: z.literal("Azure", { error: "Select Azure as the provider kind" }),
        azure: z.object({
          resource_type: z.enum(["OpenAI", "Foundry"], {
            error: "Select Azure OpenAI or Azure AI Foundry",
          }),
          resource_name: z
            .string({ error: "Resource name is required" })
            .min(1, { error: "Resource name is required" })
            .max(64, { error: "Resource name must be at most 64 characters" }),
          project: z
            .string({ error: "Foundry project must be text" })
            .min(1, { error: "Foundry project is required" })
            .max(64, { error: "Foundry project must be at most 64 characters" })
            .optional(),
          api_version: z
            .string({ error: "API version is required" })
            .min(1, { error: "API version is required" })
            .max(64, { error: "API version must be at most 64 characters" }),
          auth_mode: z.enum(["APIKey", "ServicePrincipal"], {
            error: "Select API key or service-principal authentication",
          }),
        }),
        credentials: z.object({
          api_key: apiKeyCredentialsSchema.shape.api_key,
          client_id: credential("Client ID"),
          tenant_id: credential("Tenant ID"),
          client_secret: credential("Client secret"),
        }),
      }),
      z.object({
        ...providerFields,
        models: z.array(inferenceModelInput).max(500),
        kind: z.literal("OpenAICompatible", {
          error: "Select OpenAI-compatible as the provider kind",
        }),
        openai_compatible: compatibleProviderConfigSchema,
        credentials: apiKeyCredentialsSchema,
      }),
      z.object({
        ...providerFields,
        models: z.array(inferenceModelInput).max(500),
        kind: z.literal("AnthropicCompatible", {
          error: "Select Anthropic-compatible as the provider kind",
        }),
        anthropic_compatible: compatibleProviderConfigSchema,
        credentials: apiKeyCredentialsSchema,
      }),
    ],
    { error: "Select a supported provider kind" }
  )
  .superRefine((value, ctx) => {
    if (value.kind === "Azure") {
      if (value.azure.resource_type === "Foundry" && !value.azure.project) {
        ctx.addIssue({
          code: "custom",
          path: ["azure", "project"],
          message: "Foundry project is required for Azure AI Foundry",
        })
      }
      if (value.azure.resource_type === "OpenAI" && value.azure.project) {
        ctx.addIssue({
          code: "custom",
          path: ["azure", "project"],
          message: "Foundry project is only valid for Azure AI Foundry",
        })
      }
    }
    const isOpenAICompatible = value.kind === "OpenAICompatible"
    const isAnthropicCompatible = value.kind === "AnthropicCompatible"
    if (!isOpenAICompatible && !isAnthropicCompatible) {
      return
    }
    const field = isOpenAICompatible ? "openai_compatible" : "anthropic_compatible"
    const config = isOpenAICompatible ? value.openai_compatible : value.anthropic_compatible
    if (config.path && config.path_prefix) {
      ctx.addIssue({
        code: "custom",
        path: [field, "path_prefix"],
        message: "Use either path or path prefix, not both",
      })
    }
    if (config.auth_mode === "APIKey" && !config.auth_header) {
      ctx.addIssue({
        code: "custom",
        path: [field, "auth_header"],
        message: "Authentication header is required for API-key authentication",
      })
    }
    if (config.auth_header && gatewayControlledHeaders.has(config.auth_header)) {
      ctx.addIssue({
        code: "custom",
        path: [field, "auth_header"],
        message: "Authentication header is controlled by the gateway",
      })
    }
    if (config.auth_mode === "None" && (config.auth_header || config.auth_prefix)) {
      ctx.addIssue({
        code: "custom",
        path: [field, "auth_mode"],
        message: "Authentication header and prefix require API-key authentication",
      })
    }
    const names = new Set<string>()
    for (const [index, header] of (config.headers ?? []).entries()) {
      if (names.has(header.name)) {
        ctx.addIssue({
          code: "custom",
          path: [field, "headers", index, "name"],
          message: "Header name must be unique",
        })
      }
      names.add(header.name)
      if (gatewayControlledHeaders.has(header.name) || credentialHeaders.has(header.name)) {
        ctx.addIssue({
          code: "custom",
          path: [field, "headers", index, "name"],
          message: "Static header is controlled by the gateway",
        })
      }
      if (header.name === config.auth_header) {
        ctx.addIssue({
          code: "custom",
          path: [field, "headers", index, "name"],
          message: "Static header must not conflict with the authentication header",
        })
      }
    }
  })

type Entry = InferenceProviderCatalogEntry
function compatible(entry: Entry, fallback: string) {
  return {
    base_url: entry.base_url ?? "",
    formats: entry.formats,
    auth_mode: "APIKey" as const,
    auth_header: entry.auth_header ?? fallback,
    auth_prefix: entry.auth_prefix,
  }
}
const providerKinds = {
  OpenAI: (e) => ({ kind: "OpenAI", openai: { base_url: e.base_url } }),
  Anthropic: (e) => ({ kind: "Anthropic", anthropic: { base_url: e.base_url } }),
  Gemini: (e) => ({ kind: "Gemini", gemini: { base_url: e.base_url } }),
  OpenAICodex: () => ({ kind: "OpenAICodex", catalog_provider: "openai" }),
  ClaudeSubscription: () => ({ kind: "ClaudeSubscription", catalog_provider: "anthropic" }),
  VertexAI: () => ({ kind: "VertexAI", vertex_ai: { project: "", region: "" } }),
  Azure: () => ({
    kind: "Azure",
    azure: {
      resource_type: "OpenAI",
      resource_name: "",
      api_version: "2025-04-01-preview",
      auth_mode: "APIKey",
    },
  }),
  Bedrock: () => ({ kind: "Bedrock", bedrock: { region: "us-east-1", auth_mode: "AccessKey" } }),
  OpenAICompatible: (e) => ({
    kind: "OpenAICompatible",
    openai_compatible: compatible(e, "authorization"),
  }),
  AnthropicCompatible: (e) => ({
    kind: "AnthropicCompatible",
    anthropic_compatible: compatible(e, "x-api-key"),
  }),
} satisfies {
  [K in InferenceProviderKind]: (
    entry: Entry
  ) => Partial<Extract<InferenceProviderWriteDiscriminatorWritable, { kind: K }>>
}

export function providerDefaults(
  entry: Entry,
  display_name: string
): InferenceProviderWriteDiscriminatorWritable {
  const config = providerKinds[entry.provider_kind](entry)
  const common = { display_name, models: [] }
  if (config.kind === "ClaudeSubscription" || config.kind === "OpenAICodex")
    return { ...common, ...config }
  return { ...common, catalog_provider: entry.provider_id, credentials: {}, ...config }
}

const requiredCredentials = {
  APIKey: { api_key: "API key is required when creating this provider" },
  AzureKey: { api_key: "API key is required for Azure API-key authentication" },
  CompatibleKey: { api_key: "API key is required when enabling API-key authentication" },
  ServiceAccount: {
    service_account_json: "Service account JSON is required when creating Vertex AI",
  },
  BearerToken: { bearer_token: "Bearer token is required for bearer-token authentication" },
  AccessKey: {
    access_key: "Access key is required with the secret key",
    secret_key: "Secret key is required with the access key",
  },
  ServicePrincipal: {
    client_id: "Client ID is required for service-principal authentication",
    tenant_id: "Tenant ID is required for service-principal authentication",
    client_secret: "Client secret is required for service-principal authentication",
  },
  None: {},
}

function credentialMode(
  value: InferenceProvider | InferenceProviderWriteDiscriminatorWritable
): keyof typeof requiredCredentials {
  switch (value.kind) {
    case "OpenAICodex":
    case "ClaudeSubscription":
      return "None"
    case "VertexAI":
      return "ServiceAccount"
    case "Bedrock":
      return value.bedrock.auth_mode
    case "Azure":
      return value.azure.auth_mode === "APIKey" ? "AzureKey" : "ServicePrincipal"
    case "OpenAICompatible":
      return value.openai_compatible.auth_mode === "None" ? "None" : "CompatibleKey"
    case "AnthropicCompatible":
      return value.anthropic_compatible.auth_mode === "None" ? "None" : "CompatibleKey"
    default:
      return "APIKey"
  }
}

export function providerSchema(
  provider?: InferenceProvider | InferenceProviderWriteDiscriminatorWritable
) {
  return providerFormSchema.superRefine((value, ctx) => {
    if (!("credentials" in value)) return
    const mode = credentialMode(value)
    const fields = Object.entries(requiredCredentials[mode])
    const credentials: Record<string, string | undefined> = value.credentials
    if (
      provider &&
      mode === credentialMode(provider) &&
      !fields.some(([name]) => credentials[name]?.trim())
    )
      return
    for (const [name, message] of fields) {
      if (!credentials[name]?.trim())
        ctx.addIssue({ code: "custom", path: ["credentials", name], message })
    }
  })
}
