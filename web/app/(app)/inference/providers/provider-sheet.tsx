"use client"

import { LoadingButton } from "@/components/interior/loading-button"
import { zodResolver } from "@hookform/resolvers/zod"
import { queryOptions, useQuery } from "@tanstack/react-query"
import { defaultFilter } from "cmdk"
import {
  Brain,
  Cable,
  Check,
  ChevronsUpDown,
  CircleAlert,
  Cloud,
  ExternalLink,
  KeyRound,
  Pencil,
  Plus,
  Save,
  ShieldCheck,
  ShieldOff,
  Tag,
  Trash2,
  TriangleAlert,
  Upload,
} from "lucide-react"
import * as React from "react"
import {
  Controller,
  useController,
  useFieldArray,
  useForm,
  useFormState,
  useWatch,
  type Control,
  type FieldPath,
} from "react-hook-form"
import { toast } from "sonner"
import * as z from "zod"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import {
  Accordion,
  AccordionContent,
  AccordionItem,
  AccordionTrigger,
} from "@/components/ui/accordion"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/ui/command"
import { CopyButton } from "@/components/interior/copy-button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { MultiSelectDropdown } from "@/components/ui/multi-select-dropdown"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetFooter,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { Spinner } from "@/components/ui/spinner"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"
import {
  listInferenceProviderCatalogAction,
  getInferenceProviderUsageAction,
  pollInferenceProviderOAuthAction,
  refreshInferenceProviderModelsAction,
  saveInferenceProviderAction,
  startInferenceProviderOAuthAction,
  completeClaudeSubscriptionOAuthAction,
  suggestInferenceModelsAction,
  type InferenceProviderActionScope,
} from "@/data/inference-provider.actions"
import { formatCompactNumber } from "@/lib/format"
import {
  type InferenceModel,
  type InferenceProvider,
  type InferenceProviderKind,
  type InferenceProviderWriteDiscriminatorWritable,
} from "@/lib/gateway/client"
import {
  zInferenceModel,
  zInferenceModelCapabilities,
  zInferenceModelEndpoint,
  zInferenceModelLimits,
  zInferenceModelModalities,
  zInferenceModelModality,
  zInferenceProviderFormat,
  zInferenceProviderFormats,
  zInferenceProviderWriteDiscriminatorWritable,
} from "@/lib/gateway/client/zod.gen"
import { inferenceModelInput } from "@/data/schema"
import { ProviderIcon, providerKindLabels } from "./provider-shared"
import { cn } from "@/lib/utils"

const blankModel: InferenceModel = {
  id: "",
  display_name: "",
  capabilities: { attachment: false, reasoning: false, temperature: true, tool_call: true },
  modalities: { input: ["text"], output: ["text"] },
  limits: { context: 128000, output: 16384 },
}

const capabilities = zInferenceModelCapabilities.keyof().options
const providerFormats = zInferenceProviderFormat.shape.type.options
const maxProviderFormats = z.toJSONSchema(zInferenceProviderFormats).maxItems ?? Infinity
const limitFields = zInferenceModelLimits.keyof().options
const modalityFields = zInferenceModelModalities.keyof().options

function isSubscriptionProvider(kind: InferenceProviderKind) {
  return kind === "OpenAICodex" || kind === "ClaudeSubscription"
}

type SubscriptionOAuthState =
  | { status: "idle" | "starting" }
  | Awaited<ReturnType<typeof startInferenceProviderOAuthAction>>
  | Awaited<ReturnType<typeof completeClaudeSubscriptionOAuthAction>>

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

const baseURLSchema = z
  .url({ error: "Enter a valid base URL" })
  .max(2048, { error: "Base URL must be at most 2,048 characters" })
  .optional()

const apiKeyCredentialsSchema = z.object({
  api_key: z
    .string({ error: "API key must be text" })
    .max(49152, { error: "API key must be at most 48 KB" })
    .optional(),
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

const compatibleProviderConfigSchema = z.object({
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
  allow_private_endpoint: z
    .boolean({ error: "Choose whether private endpoints are allowed" })
    .optional()
    .default(false),
  skip_tls_verify: z
    .boolean({ error: "Choose whether TLS verification is required" })
    .optional()
    .default(false),
})

const providerServerErrorFields = new Map<
  string,
  FieldPath<InferenceProviderWriteDiscriminatorWritable>
>([
  ["display_name", "display_name"],
  ["catalog_provider", "catalog_provider"],
  ["kind", "catalog_provider"],
  ["openai.base_url", "openai.base_url"],
  ["anthropic.base_url", "anthropic.base_url"],
  ["gemini.base_url", "gemini.base_url"],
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
  ["openai_compatible.base_url", "openai_compatible.base_url"],
  ["openai_compatible.path", "openai_compatible.path"],
  ["openai_compatible.path_prefix", "openai_compatible.path_prefix"],
  ["openai_compatible.formats", "openai_compatible.formats"],
  ["openai_compatible.auth_mode", "openai_compatible.auth_mode"],
  ["openai_compatible.auth_header", "openai_compatible.auth_header"],
  ["openai_compatible.auth_prefix", "openai_compatible.auth_prefix"],
  ["openai_compatible.headers", "openai_compatible.headers"],
  ["openai_compatible.allow_private_endpoint", "openai_compatible.allow_private_endpoint"],
  ["openai_compatible.skip_tls_verify", "openai_compatible.skip_tls_verify"],
  ["anthropic_compatible", "anthropic_compatible.base_url"],
  ["anthropic_compatible.base_url", "anthropic_compatible.base_url"],
  ["anthropic_compatible.path", "anthropic_compatible.path"],
  ["anthropic_compatible.path_prefix", "anthropic_compatible.path_prefix"],
  ["anthropic_compatible.formats", "anthropic_compatible.formats"],
  ["anthropic_compatible.auth_mode", "anthropic_compatible.auth_mode"],
  ["anthropic_compatible.auth_header", "anthropic_compatible.auth_header"],
  ["anthropic_compatible.auth_prefix", "anthropic_compatible.auth_prefix"],
  ["anthropic_compatible.headers", "anthropic_compatible.headers"],
  ["anthropic_compatible.allow_private_endpoint", "anthropic_compatible.allow_private_endpoint"],
  ["anthropic_compatible.skip_tls_verify", "anthropic_compatible.skip_tls_verify"],
])

const providerServerErrorPathSchema = z
  .union([
    z.literal("models"),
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
        openai: z.object({ base_url: baseURLSchema }),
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
        anthropic: z.object({ base_url: baseURLSchema }),
        credentials: apiKeyCredentialsSchema,
      }),
      z.object({
        ...providerFields,
        kind: z.literal("Gemini", { error: "Select Gemini as the provider kind" }),
        gemini: z.object({ base_url: baseURLSchema }),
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
          access_key: z
            .string({ error: "Access key must be text" })
            .max(49152, { error: "Access key must be at most 48 KB" })
            .optional(),
          secret_key: z
            .string({ error: "Secret key must be text" })
            .max(49152, { error: "Secret key must be at most 48 KB" })
            .optional(),
          session_token: z
            .string({ error: "Session token must be text" })
            .max(49152, { error: "Session token must be at most 48 KB" })
            .optional(),
          bearer_token: z
            .string({ error: "Bearer token must be text" })
            .max(49152, { error: "Bearer token must be at most 48 KB" })
            .optional(),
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
          client_id: z
            .string({ error: "Client ID must be text" })
            .max(49152, { error: "Client ID must be at most 48 KB" })
            .optional(),
          tenant_id: z
            .string({ error: "Tenant ID must be text" })
            .max(49152, { error: "Tenant ID must be at most 48 KB" })
            .optional(),
          client_secret: z
            .string({ error: "Client secret must be text" })
            .max(49152, { error: "Client secret must be at most 48 KB" })
            .optional(),
        }),
      }),
      z.object({
        ...providerFields,
        kind: z.literal("OpenAICompatible", {
          error: "Select OpenAI-compatible as the provider kind",
        }),
        openai_compatible: compatibleProviderConfigSchema,
        credentials: apiKeyCredentialsSchema,
      }),
      z.object({
        ...providerFields,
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

/**
 * ProviderSheet hosts the create/edit form for an inference provider. The
 * sheet keeps a fixed header and footer so the primary action stays visible
 * while the long form scrolls. It also guards against accidental dismissal
 * when the form has unsaved changes.
 */
export function ProviderSheet({
  provider,
  open,
  onOpenChange,
  scope,
}: {
  provider?: InferenceProvider
  open: boolean
  onOpenChange: (open: boolean) => void
  scope: InferenceProviderActionScope
}) {
  const defaults = provider
    ? zInferenceProviderWriteDiscriminatorWritable.parse(
        isSubscriptionProvider(provider.kind) ? provider : { ...provider, credentials: {} }
      )
    : ({
        display_name: "",
        catalog_provider: "openai",
        kind: "OpenAI",
        openai: {},
        models: [],
        credentials: {},
      } satisfies InferenceProviderWriteDiscriminatorWritable)
  const formSchema = React.useMemo(
    () =>
      providerFormSchema.superRefine((values, ctx) => {
        const isCreate = provider === undefined
        if (values.kind === "OpenAICodex" || values.kind === "ClaudeSubscription") {
          return
        }
        if (values.kind === "OpenAI" || values.kind === "Anthropic" || values.kind === "Gemini") {
          if (isCreate && !values.credentials.api_key?.trim()) {
            ctx.addIssue({
              code: "custom",
              path: ["credentials", "api_key"],
              message: "API key is required when creating this provider",
            })
          }
          return
        }
        if (values.kind === "VertexAI") {
          const document = values.credentials.service_account_json
          if (!document?.trim()) {
            if (isCreate) {
              ctx.addIssue({
                code: "custom",
                path: ["credentials", "service_account_json"],
                message: "Service account JSON is required when creating Vertex AI",
              })
            }
          }
          return
        }
        if (values.kind === "Bedrock") {
          const authChanged =
            provider?.kind === "Bedrock" && provider.bedrock.auth_mode !== values.bedrock.auth_mode
          if (values.bedrock.auth_mode === "BearerToken") {
            if ((isCreate || authChanged) && !values.credentials.bearer_token?.trim()) {
              ctx.addIssue({
                code: "custom",
                path: ["credentials", "bearer_token"],
                message: "Bearer token is required for bearer-token authentication",
              })
            }
            return
          }
          const hasAccessKey = Boolean(values.credentials.access_key?.trim())
          const hasSecretKey = Boolean(values.credentials.secret_key?.trim())
          if ((isCreate || authChanged || hasSecretKey) && !hasAccessKey) {
            ctx.addIssue({
              code: "custom",
              path: ["credentials", "access_key"],
              message: "Access key is required with the secret key",
            })
          }
          if ((isCreate || authChanged || hasAccessKey) && !hasSecretKey) {
            ctx.addIssue({
              code: "custom",
              path: ["credentials", "secret_key"],
              message: "Secret key is required with the access key",
            })
          }
          return
        }
        if (values.kind === "Azure") {
          const authChanged =
            provider?.kind === "Azure" && provider.azure.auth_mode !== values.azure.auth_mode
          if (values.azure.auth_mode === "APIKey") {
            if ((isCreate || authChanged) && !values.credentials.api_key?.trim()) {
              ctx.addIssue({
                code: "custom",
                path: ["credentials", "api_key"],
                message: "API key is required for Azure API-key authentication",
              })
            }
            return
          }
          const credentials = values.credentials
          const hasAny = Boolean(
            credentials.client_id?.trim() ||
            credentials.tenant_id?.trim() ||
            credentials.client_secret?.trim()
          )
          const needsAll = isCreate || authChanged || hasAny
          if (needsAll && !credentials.client_id?.trim()) {
            ctx.addIssue({
              code: "custom",
              path: ["credentials", "client_id"],
              message: "Client ID is required for service-principal authentication",
            })
          }
          if (needsAll && !credentials.tenant_id?.trim()) {
            ctx.addIssue({
              code: "custom",
              path: ["credentials", "tenant_id"],
              message: "Tenant ID is required for service-principal authentication",
            })
          }
          if (needsAll && !credentials.client_secret?.trim()) {
            ctx.addIssue({
              code: "custom",
              path: ["credentials", "client_secret"],
              message: "Client secret is required for service-principal authentication",
            })
          }
          return
        }
        const config =
          values.kind === "OpenAICompatible"
            ? values.openai_compatible
            : values.anthropic_compatible
        const currentAuthMode =
          provider?.kind === "OpenAICompatible"
            ? provider.openai_compatible.auth_mode
            : provider?.kind === "AnthropicCompatible"
              ? provider.anthropic_compatible.auth_mode
              : undefined
        const authEnabled = config.auth_mode === "APIKey"
        const authChanged = currentAuthMode !== undefined && currentAuthMode !== config.auth_mode
        if (authEnabled && (isCreate || authChanged) && !values.credentials.api_key?.trim()) {
          ctx.addIssue({
            code: "custom",
            path: ["credentials", "api_key"],
            message: "API key is required when enabling API-key authentication",
          })
        }
      }),
    [provider]
  )
  const form = useForm<InferenceProviderWriteDiscriminatorWritable>({
    defaultValues: defaults,
    resolver: zodResolver(formSchema),
    criteriaMode: "all",
  })
  const {
    fields: modelFields,
    replace: replaceModels,
    remove: removeModel,
  } = useFieldArray({
    control: form.control,
    name: "models",
    keyName: "key",
  })
  const kind = useWatch({ control: form.control, name: "kind", defaultValue: defaults.kind })
  const isSubscription = isSubscriptionProvider(kind)
  const compatibleField =
    kind === "AnthropicCompatible" ? "anthropic_compatible" : "openai_compatible"
  const isCompatibleKind = kind === "OpenAICompatible" || kind === "AnthropicCompatible"
  const headers = useFieldArray({
    control: form.control,
    name: `${compatibleField}.headers`,
    keyName: "key",
  })
  const catalogProvider = useWatch({
    control: form.control,
    name: "catalog_provider",
    defaultValue: defaults.catalog_provider,
  })
  const azureResourceType = useWatch({ control: form.control, name: "azure.resource_type" })
  const azureAuthMode = useWatch({ control: form.control, name: "azure.auth_mode" })
  const customAuthMode = useWatch({
    control: form.control,
    name: `${compatibleField}.auth_mode`,
  })
  const bedrockAuthMode = useWatch({ control: form.control, name: "bedrock.auth_mode" })
  const [providerPickerOpen, setProviderPickerOpen] = React.useState(false)
  const formState = useFormState({ control: form.control })
  const { getFieldState, getValues } = form
  const [editingModel, setEditingModel] = React.useState<number>()
  const [submitError, setSubmitError] = React.useState("")
  const [submitErrors, setSubmitErrors] = React.useState<string[]>([])
  const [claudeCallback, setClaudeCallback] = React.useState("")
  const [claudeCallbackError, setClaudeCallbackError] = React.useState("")
  const [subscriptionOAuth, setSubscriptionOAuth] = React.useState<SubscriptionOAuthState>({
    status: "idle",
  })
  const connected =
    subscriptionOAuth.status === "connected" ? subscriptionOAuth.connection : undefined
  const signingIn =
    subscriptionOAuth.status === "authorization" || subscriptionOAuth.status === "challenge"
  const [impact, setImpact] = React.useState<{
    values: InferenceProviderWriteDiscriminatorWritable
    pools: string[]
    sandboxes: string[]
  }>()
  const [pending, startTransition] = React.useTransition()

  const providerCatalog = useQuery(
    queryOptions({
      queryKey: ["inferenceProviderCatalog", scope],
      enabled: open,
      queryFn: async () => {
        const result = await listInferenceProviderCatalogAction(scope)
        if (result.error) throw new Error(result.error.message)
        return result.data.providers
      },
      retry: false,
      refetchOnWindowFocus: false,
      gcTime: 0,
    })
  )
  const catalog = providerCatalog.isSuccess ? providerCatalog.data : []

  const providerID = provider?.id
  const modelCatalog = useQuery(
    queryOptions({
      queryKey: [
        "inferenceModels",
        scope,
        catalogProvider,
        kind,
        providerID,
        provider?.resource_version,
      ],
      enabled:
        open && Boolean(catalogProvider) && (!isSubscription || Boolean(providerID)) && !connected,
      queryFn: async () => {
        const result =
          isSubscriptionProvider(kind) && providerID
            ? await refreshInferenceProviderModelsAction(scope, providerID)
            : await suggestInferenceModelsAction(scope, catalogProvider, kind)
        if (result.error) throw new Error(result.error.message)
        return result.data
      },
      retry: false,
      refetchOnWindowFocus: false,
      gcTime: 0,
    })
  )
  const suggestions = connected?.models ?? modelCatalog.data?.models ?? []
  const availableIDs = new Set(connected?.models.map((model) => model.id))
  const unavailableModels = connected
    ? modelFields.filter((model) => !availableIDs.has(model.id))
    : []

  const applySubscriptionConnection = React.useCallback(
    (result: Extract<SubscriptionOAuthState, { status: "connected" }>) => {
      setSubscriptionOAuth(result)
      setSubmitError("")
      setSubmitErrors([])
      // Tickets validate full model metadata. Keep selected IDs and leave
      // unavailable models visible so the user can remove them explicitly.
      const available = new Map(result.connection.models.map((model) => [model.id, model]))
      const selected = provider ? getValues("models") : result.connection.models
      replaceModels(selected.map((model) => available.get(model.id) ?? model))
    },
    [getValues, provider, replaceModels]
  )

  React.useEffect(() => {
    if (!open || subscriptionOAuth.status !== "challenge") {
      return
    }

    let cancelled = false
    let timer: ReturnType<typeof setTimeout>
    const poll = (interval: number) => {
      timer = setTimeout(() => {
        void pollInferenceProviderOAuthAction(scope).then((result) => {
          if (cancelled) {
            return
          }
          if (result.status === "pending") {
            poll(result.interval)
            return
          }
          if (result.status === "error") {
            setSubscriptionOAuth(result)
            return
          }
          applySubscriptionConnection(result)
        })
      }, interval * 1000)
    }
    poll(subscriptionOAuth.interval)

    return () => {
      cancelled = true
      clearTimeout(timer)
    }
  }, [applySubscriptionConnection, open, scope, subscriptionOAuth])

  const selectedCatalogEntry = catalog.find(
    (entry) => entry.provider_id === catalogProvider && entry.provider_kind === kind
  )

  function connectSubscription() {
    if (!isSubscription) return
    setClaudeCallback("")
    setClaudeCallbackError("")
    setSubscriptionOAuth({ status: "starting" })
    setSubmitError("")
    startTransition(async () => {
      const result = await startInferenceProviderOAuthAction(
        scope,
        kind,
        provider ? { id: provider.id, resourceVersion: provider.resource_version } : undefined
      )
      setSubscriptionOAuth(result)
      if (result.status !== "challenge" && result.status !== "authorization") {
        return
      }
      window.open(result.verificationUri, "_blank", "noopener,noreferrer")
    })
  }

  function completeClaudeSignIn() {
    startTransition(async () => {
      const result = await completeClaudeSubscriptionOAuthAction(scope, claudeCallback)
      if (result.status === "error") {
        setClaudeCallbackError(result.message)
        return
      }
      setClaudeCallback("")
      setClaudeCallbackError("")
      applySubscriptionConnection(result)
    })
  }

  function save(values: InferenceProviderWriteDiscriminatorWritable) {
    setSubmitError("")
    setSubmitErrors([])
    form.clearErrors()
    startTransition(async () => {
      const body = { provider: values, oauth_ticket: connected?.ticket }
      const result = await saveInferenceProviderAction(
        scope,
        provider
          ? {
              providerName: provider.id,
              body: { ...body, resource_version: provider.resource_version },
            }
          : { body }
      )
      if (result.error) {
        const details: string[] = []
        const oauthErrors: string[] = []
        const messages = new Map<FieldPath<InferenceProviderWriteDiscriminatorWritable>, string[]>()
        for (const error of result.error.errors ?? []) {
          const errorField = error.field.startsWith("provider.")
            ? error.field.slice("provider.".length)
            : error.field
          if (errorField === "oauth_ticket") {
            oauthErrors.push(error.message)
            continue
          }
          const field =
            providerServerErrorFields.get(errorField) ??
            providerServerErrorPathSchema.safeParse(errorField).data
          if (field) {
            messages.set(field, [...(messages.get(field) ?? []), error.message])
            continue
          }
          details.push(error.message)
        }
        let shouldFocus = true
        for (const [field, errors] of messages) {
          form.setError(
            field,
            { type: "server", message: errors[0], types: { server: errors } },
            { shouldFocus }
          )
          shouldFocus = false
        }
        if (oauthErrors.length) {
          setSubscriptionOAuth({ status: "error", message: oauthErrors.join("\n") })
        }
        if (!result.error.errors?.length || details.length > 0) {
          setSubmitError(result.error.message)
          setSubmitErrors(details)
        }
        return
      }
      toast.success(provider ? "Inference provider updated" : "Inference provider created")
      form.reset()
      onOpenChange(false)
    })
  }

  function handleSubmit(values: InferenceProviderWriteDiscriminatorWritable) {
    if (!provider) {
      if (isSubscription && !connected) {
        setSubmitError("Connect the subscription before adding this provider")
        return
      }
      save(values)
      return
    }

    const current = new Map(provider.models.map((model) => [model.id, model]))
    const changed =
      provider.models.length !== values.models.length ||
      values.models.some((model) => {
        const prior = current.get(model.id)
        return (
          !prior ||
          JSON.stringify(prior.capabilities) !== JSON.stringify(model.capabilities) ||
          JSON.stringify(prior.modalities) !== JSON.stringify(model.modalities) ||
          JSON.stringify(prior.limits) !== JSON.stringify(model.limits) ||
          JSON.stringify(prior.endpoints) !== JSON.stringify(model.endpoints)
        )
      })
    if (!changed) {
      save(values)
      return
    }

    startTransition(async () => {
      const result = await getInferenceProviderUsageAction(scope, provider.id)
      if (result.error) {
        setSubmitError(result.error.message)
        return
      }
      const pools = result.usage?.pools ?? []
      if (pools.length === 0) {
        save(values)
        return
      }
      setImpact({
        values,
        pools,
        sandboxes: result.usage?.sandboxes ?? [],
      })
    })
  }

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="half">
        <SheetHeader>
          <SheetTitle className="flex items-center gap-2">
            {provider ? (
              <ProviderIcon
                provider={provider.catalog_provider}
                kind={provider.kind}
                className="size-4"
              />
            ) : null}
            {provider ? "Edit inference provider" : "Add inference provider"}
          </SheetTitle>
          <SheetDescription className="sr-only">
            {provider ? "Edit inference provider" : "Add inference provider"}
          </SheetDescription>
          {provider ? (
            <div className="flex items-center gap-1 pt-1 text-xs text-muted-foreground">
              <code className="font-mono">{provider.id}</code>
              <CopyButton content={provider.id} />
            </div>
          ) : null}
        </SheetHeader>

        <form
          className="flex min-h-0 flex-1 flex-col"
          onSubmit={form.handleSubmit(handleSubmit, () => {
            setSubmitError("")
            setSubmitErrors([])
          })}
          noValidate
        >
          <SheetBody>
            <FieldGroup>
              <FormSection icon={Tag} title="Identity">
                <Field data-invalid={Boolean(formState.errors.display_name)}>
                  <FieldLabel htmlFor="provider-display-name" required>
                    Display name
                  </FieldLabel>
                  <Input
                    id="provider-display-name"
                    placeholder="Production OpenAI"
                    autoComplete="off"
                    aria-invalid={Boolean(formState.errors.display_name)}
                    {...form.register("display_name")}
                    aria-describedby="provider-display-name-error"
                    aria-required="true"
                  />
                  <FieldError
                    errors={[formState.errors.display_name]}
                    id="provider-display-name-error"
                  />
                </Field>
                <Field data-invalid={Boolean(formState.errors.catalog_provider)}>
                  <FieldLabel required>Provider</FieldLabel>
                  <Controller
                    control={form.control}
                    name="catalog_provider"
                    render={({ field }) => (
                      <Popover open={providerPickerOpen} onOpenChange={setProviderPickerOpen}>
                        <PopoverTrigger asChild>
                          <Button
                            type="button"
                            variant="outline"
                            role="combobox"
                            aria-expanded={providerPickerOpen}
                            aria-invalid={Boolean(
                              formState.errors.catalog_provider || formState.errors.kind
                            )}
                            disabled={Boolean(provider) || providerCatalog.isFetching || pending}
                            className="w-full justify-between font-normal"
                          >
                            <span className="flex min-w-0 items-center gap-2">
                              <ProviderIcon
                                provider={catalogProvider}
                                kind={kind}
                                className="size-4 shrink-0"
                              />
                              <span className="truncate">
                                {selectedCatalogEntry?.name ??
                                  provider?.display_name ??
                                  field.value}
                              </span>
                              <span className="shrink-0 text-xs text-muted-foreground">
                                {providerKindLabels[kind]}
                              </span>
                            </span>
                            <ChevronsUpDown className="size-4 shrink-0 text-muted-foreground" />
                          </Button>
                        </PopoverTrigger>
                        <PopoverContent
                          align="start"
                          className="w-(--radix-popover-trigger-width) p-0"
                        >
                          <Command
                            filter={(value, search, keywords) =>
                              defaultFilter(value, search, keywords) > 0 ? 1 : 0
                            }
                          >
                            <CommandInput placeholder="Search providers..." />
                            <CommandList>
                              <CommandEmpty>No provider found.</CommandEmpty>
                              <CommandGroup>
                                {catalog.map((entry) => (
                                  <CommandItem
                                    key={`${entry.provider_id}:${entry.provider_kind}`}
                                    value={`${entry.name} ${entry.provider_id} ${providerKindLabels[entry.provider_kind]}`}
                                    onSelect={() => {
                                      setSubscriptionOAuth({ status: "idle" })
                                      const displayName = getFieldState("display_name").isDirty
                                        ? form.getValues("display_name")
                                        : entry.name
                                      const modelDefaults = {
                                        display_name: displayName,
                                        models: [],
                                      }
                                      const common = {
                                        ...modelDefaults,
                                        catalog_provider: entry.provider_id,
                                        credentials: {},
                                      }
                                      switch (entry.provider_kind) {
                                        case "OpenAI":
                                          form.reset({
                                            ...common,
                                            kind: "OpenAI",
                                            openai: { base_url: entry.base_url },
                                          })
                                          break
                                        case "OpenAICodex":
                                          form.reset({
                                            ...modelDefaults,
                                            kind: "OpenAICodex",
                                            catalog_provider: "openai",
                                          })
                                          break
                                        case "ClaudeSubscription":
                                          form.reset({
                                            ...modelDefaults,
                                            kind: "ClaudeSubscription",
                                            catalog_provider: "anthropic",
                                          })
                                          break
                                        case "Anthropic":
                                          form.reset({
                                            ...common,
                                            kind: "Anthropic",
                                            anthropic: { base_url: entry.base_url },
                                          })
                                          break
                                        case "Gemini":
                                          form.reset({
                                            ...common,
                                            kind: "Gemini",
                                            gemini: { base_url: entry.base_url },
                                          })
                                          break
                                        case "VertexAI":
                                          form.reset({
                                            ...common,
                                            kind: "VertexAI",
                                            vertex_ai: { project: "", region: "" },
                                          })
                                          break
                                        case "Bedrock":
                                          form.reset({
                                            ...common,
                                            kind: "Bedrock",
                                            bedrock: {
                                              region: "us-east-1",
                                              auth_mode: "AccessKey",
                                            },
                                          })
                                          break
                                        case "Azure":
                                          form.reset({
                                            ...common,
                                            kind: "Azure",
                                            azure: {
                                              resource_type: "OpenAI",
                                              resource_name: "",
                                              api_version: "2025-04-01-preview",
                                              auth_mode: "APIKey",
                                            },
                                          })
                                          break
                                        case "OpenAICompatible":
                                          form.reset({
                                            ...common,
                                            kind: "OpenAICompatible",
                                            openai_compatible: {
                                              base_url: entry.base_url ?? "",
                                              formats: entry.formats,
                                              auth_mode: "APIKey",
                                              auth_header: entry.auth_header ?? "authorization",
                                              auth_prefix: entry.auth_prefix,
                                            },
                                          })
                                          break
                                        case "AnthropicCompatible":
                                          form.reset({
                                            ...common,
                                            kind: "AnthropicCompatible",
                                            anthropic_compatible: {
                                              base_url: entry.base_url ?? "",
                                              formats: entry.formats,
                                              auth_mode: "APIKey",
                                              auth_header: entry.auth_header ?? "x-api-key",
                                              auth_prefix: entry.auth_prefix,
                                            },
                                          })
                                          break
                                      }
                                      setProviderPickerOpen(false)
                                    }}
                                  >
                                    <ProviderIcon
                                      provider={entry.provider_id}
                                      kind={entry.provider_kind}
                                      className="size-4"
                                    />
                                    <span className="min-w-0 flex-1 truncate">{entry.name}</span>
                                    <span className="text-xs text-muted-foreground">
                                      {providerKindLabels[entry.provider_kind]}
                                    </span>
                                    <Check
                                      className={cn(
                                        "size-4",
                                        entry.provider_id === catalogProvider &&
                                          entry.provider_kind === kind
                                          ? "opacity-100"
                                          : "opacity-0"
                                      )}
                                    />
                                  </CommandItem>
                                ))}
                              </CommandGroup>
                            </CommandList>
                          </Command>
                        </PopoverContent>
                      </Popover>
                    )}
                  />
                  <FieldError errors={[formState.errors.catalog_provider, formState.errors.kind]} />
                  {providerCatalog.isError ? (
                    <FieldDescription>
                      We could not load the provider catalog. Reopen the form to try again.
                    </FieldDescription>
                  ) : null}
                  {provider ? (
                    <FieldDescription>
                      After creation, you cannot change the provider or kind.
                    </FieldDescription>
                  ) : null}
                </Field>
              </FormSection>

              <FormSection icon={Cable} title="Connection">
                {kind === "VertexAI" && (
                  <>
                    <Field>
                      <FieldLabel required>Project</FieldLabel>
                      <Input
                        autoComplete="off"
                        aria-invalid={getFieldState("vertex_ai.project", formState).invalid}
                        {...form.register("vertex_ai.project")}
                        aria-required="true"
                      />
                      <FieldError errors={[getFieldState("vertex_ai.project", formState).error]} />
                    </Field>
                    <Field>
                      <FieldLabel required>Region</FieldLabel>
                      <Input
                        placeholder="us-central1"
                        autoComplete="off"
                        aria-invalid={getFieldState("vertex_ai.region", formState).invalid}
                        {...form.register("vertex_ai.region")}
                        aria-required="true"
                      />
                      <FieldError errors={[getFieldState("vertex_ai.region", formState).error]} />
                    </Field>
                  </>
                )}
                {kind === "Bedrock" && (
                  <>
                    <Field>
                      <FieldLabel required>Region</FieldLabel>
                      <Input
                        placeholder="us-east-1"
                        autoComplete="off"
                        aria-invalid={getFieldState("bedrock.region", formState).invalid}
                        {...form.register("bedrock.region")}
                        aria-required="true"
                      />
                      <FieldError errors={[getFieldState("bedrock.region", formState).error]} />
                    </Field>
                    <Field>
                      <FieldLabel required>Authentication</FieldLabel>
                      <Controller
                        control={form.control}
                        name="bedrock.auth_mode"
                        defaultValue="AccessKey"
                        render={({ field, fieldState }) => (
                          <Select
                            value={field.value}
                            onValueChange={(value) => {
                              field.onChange(value)
                              form.setValue(
                                "credentials",
                                {},
                                {
                                  shouldDirty: true,
                                  shouldValidate: true,
                                }
                              )
                            }}
                          >
                            <SelectTrigger
                              className="w-full"
                              aria-invalid={fieldState.invalid}
                              aria-required="true"
                            >
                              <SelectValue />
                            </SelectTrigger>
                            <SelectContent>
                              <SelectItem value="AccessKey">
                                <KeyRound /> AWS access keys
                              </SelectItem>
                              <SelectItem value="BearerToken">
                                <KeyRound /> Bedrock API key
                              </SelectItem>
                            </SelectContent>
                          </Select>
                        )}
                      />
                      <FieldError errors={[getFieldState("bedrock.auth_mode", formState).error]} />
                    </Field>
                  </>
                )}
                {kind === "Azure" && (
                  <>
                    <Field>
                      <FieldLabel required>Resource type</FieldLabel>
                      <Controller
                        control={form.control}
                        name="azure.resource_type"
                        defaultValue="OpenAI"
                        render={({ field, fieldState }) => (
                          <Select
                            value={field.value}
                            onValueChange={(value) => {
                              field.onChange(value)
                              if (value === "OpenAI") {
                                form.setValue("azure.project", undefined, {
                                  shouldDirty: true,
                                  shouldValidate: true,
                                })
                              }
                            }}
                          >
                            <SelectTrigger
                              className="w-full"
                              aria-invalid={fieldState.invalid}
                              aria-required="true"
                            >
                              <SelectValue />
                            </SelectTrigger>
                            <SelectContent>
                              <SelectItem value="OpenAI">
                                <Cloud /> Azure OpenAI
                              </SelectItem>
                              <SelectItem value="Foundry">
                                <Cloud /> Azure AI Foundry
                              </SelectItem>
                            </SelectContent>
                          </Select>
                        )}
                      />
                      <FieldError
                        errors={[getFieldState("azure.resource_type", formState).error]}
                      />
                    </Field>
                    <Field>
                      <FieldLabel required>Resource name</FieldLabel>
                      <Input
                        autoComplete="off"
                        aria-invalid={getFieldState("azure.resource_name", formState).invalid}
                        {...form.register("azure.resource_name")}
                        aria-required="true"
                      />
                      <FieldError
                        errors={[getFieldState("azure.resource_name", formState).error]}
                      />
                    </Field>
                    {azureResourceType === "Foundry" && (
                      <Field>
                        <FieldLabel required>Foundry project</FieldLabel>
                        <Input
                          autoComplete="off"
                          aria-invalid={getFieldState("azure.project", formState).invalid}
                          {...form.register("azure.project")}
                          aria-required="true"
                        />
                        <FieldError errors={[getFieldState("azure.project", formState).error]} />
                      </Field>
                    )}
                    <Field>
                      <FieldLabel required>API version</FieldLabel>
                      <Input
                        placeholder="2025-04-01-preview"
                        autoComplete="off"
                        aria-invalid={getFieldState("azure.api_version", formState).invalid}
                        {...form.register("azure.api_version")}
                        aria-required="true"
                      />
                      <FieldError errors={[getFieldState("azure.api_version", formState).error]} />
                    </Field>
                    <Field>
                      <FieldLabel required>Authentication</FieldLabel>
                      <Controller
                        control={form.control}
                        name="azure.auth_mode"
                        defaultValue="APIKey"
                        render={({ field, fieldState }) => (
                          <Select
                            value={field.value}
                            onValueChange={(value) => {
                              field.onChange(value)
                              form.setValue(
                                "credentials",
                                {},
                                {
                                  shouldDirty: true,
                                  shouldValidate: true,
                                }
                              )
                            }}
                          >
                            <SelectTrigger
                              className="w-full"
                              aria-invalid={fieldState.invalid}
                              aria-required="true"
                            >
                              <SelectValue />
                            </SelectTrigger>
                            <SelectContent>
                              <SelectItem value="APIKey">
                                <KeyRound /> API key
                              </SelectItem>
                              <SelectItem value="ServicePrincipal">
                                <ShieldCheck /> Service principal
                              </SelectItem>
                            </SelectContent>
                          </Select>
                        )}
                      />
                      <FieldError errors={[getFieldState("azure.auth_mode", formState).error]} />
                    </Field>
                  </>
                )}
                {isCompatibleKind && (
                  <>
                    <Field>
                      <FieldLabel required>Base URL</FieldLabel>
                      <Input
                        type="url"
                        placeholder={
                          selectedCatalogEntry?.base_url_template ?? "https://api.example.com"
                        }
                        autoComplete="off"
                        spellCheck={false}
                        aria-invalid={
                          getFieldState(`${compatibleField}.base_url`, formState).invalid
                        }
                        {...form.register(`${compatibleField}.base_url`)}
                        aria-required="true"
                      />
                      <FieldError
                        errors={[getFieldState(`${compatibleField}.base_url`, formState).error]}
                      />
                      {selectedCatalogEntry?.base_url_template ? (
                        <FieldDescription>
                          Replace the placeholders in {selectedCatalogEntry.base_url_template}.
                        </FieldDescription>
                      ) : null}
                    </Field>
                    <Field>
                      <FieldLabel required>Authentication</FieldLabel>
                      <Controller
                        control={form.control}
                        name={`${compatibleField}.auth_mode`}
                        defaultValue="APIKey"
                        render={({ field, fieldState }) => (
                          <Select
                            value={field.value}
                            onValueChange={(value) => {
                              field.onChange(value)
                              form.setValue(
                                "credentials",
                                {},
                                {
                                  shouldDirty: true,
                                  shouldValidate: true,
                                }
                              )
                              form.setValue(
                                `${compatibleField}.auth_header`,
                                value === "APIKey" ? "authorization" : undefined,
                                { shouldDirty: true, shouldValidate: true }
                              )
                              form.setValue(`${compatibleField}.auth_prefix`, undefined, {
                                shouldDirty: true,
                                shouldValidate: true,
                              })
                            }}
                          >
                            <SelectTrigger
                              className="w-full"
                              aria-invalid={fieldState.invalid}
                              aria-required="true"
                            >
                              <SelectValue />
                            </SelectTrigger>
                            <SelectContent>
                              <SelectItem value="APIKey">
                                <KeyRound /> API key
                              </SelectItem>
                              <SelectItem value="None">
                                <ShieldOff /> No authentication
                              </SelectItem>
                            </SelectContent>
                          </Select>
                        )}
                      />
                      <FieldError
                        errors={[getFieldState(`${compatibleField}.auth_mode`, formState).error]}
                      />
                    </Field>
                  </>
                )}
                {(kind === "OpenAI" ||
                  kind === "Anthropic" ||
                  kind === "Gemini" ||
                  isCompatibleKind) && (
                  <Accordion type="single" collapsible className="rounded-lg border">
                    <AccordionItem value="advanced" className="border-none">
                      <AccordionTrigger className="px-4 py-3 hover:no-underline focus-visible:border-transparent focus-visible:bg-muted/60 focus-visible:ring-0 data-[state=open]:rounded-b-none">
                        Advanced
                      </AccordionTrigger>
                      <AccordionContent className="px-4 pt-1 pb-4 [&>div]:h-auto">
                        <FieldGroup>
                          {isCompatibleKind && (
                            <Controller
                              control={form.control}
                              name={`${compatibleField}.formats`}
                              render={({ field, fieldState }) => {
                                const formats = field.value ?? []
                                return (
                                  <Field>
                                    <FieldLabel>Formats</FieldLabel>
                                    <FieldDescription>
                                      API formats the endpoint serves. A path replaces the default
                                      upstream path for its format.
                                    </FieldDescription>
                                    <div className="space-y-2">
                                      {providerFormats.map((type) => {
                                        const index = formats.findIndex(
                                          (format) => format.type === type
                                        )
                                        const selected = formats[index]
                                        const path =
                                          `${compatibleField}.formats.${index}.path` as const
                                        return (
                                          <div
                                            key={type}
                                            className="grid grid-cols-[11rem_minmax(0,1fr)] items-center gap-2"
                                          >
                                            <label className="flex h-8 cursor-pointer items-center gap-2 text-sm">
                                              <Checkbox
                                                checked={selected !== undefined}
                                                disabled={
                                                  !selected && formats.length >= maxProviderFormats
                                                }
                                                onCheckedChange={(checked) => {
                                                  const next = formats.filter(
                                                    (format) => format.type !== type
                                                  )
                                                  if (checked === true) next.push({ type })
                                                  field.onChange(next.length ? next : undefined)
                                                }}
                                              />
                                              {type}
                                            </label>
                                            {selected && (
                                              <>
                                                <Input
                                                  aria-label={`${type} path`}
                                                  placeholder="Default path"
                                                  spellCheck={false}
                                                  value={selected.path ?? ""}
                                                  aria-invalid={
                                                    getFieldState(path, formState).invalid
                                                  }
                                                  onChange={(event) =>
                                                    field.onChange(
                                                      formats.map((format) =>
                                                        format.type === type
                                                          ? {
                                                              type,
                                                              path: event.target.value || undefined,
                                                            }
                                                          : format
                                                      )
                                                    )
                                                  }
                                                />
                                                <FieldError
                                                  className="col-span-full"
                                                  errors={[getFieldState(path, formState).error]}
                                                />
                                              </>
                                            )}
                                          </div>
                                        )
                                      })}
                                    </div>
                                    <FieldError errors={[fieldState.error]} />
                                  </Field>
                                )
                              }}
                            />
                          )}
                          {kind === "OpenAI" && (
                            <Field>
                              <FieldLabel>Base URL override</FieldLabel>
                              <Input
                                type="url"
                                spellCheck={false}
                                aria-invalid={getFieldState("openai.base_url", formState).invalid}
                                {...form.register("openai.base_url", {
                                  setValueAs: (value) => value || undefined,
                                })}
                              />
                              <FieldError
                                errors={[getFieldState("openai.base_url", formState).error]}
                              />
                            </Field>
                          )}
                          {kind === "Anthropic" && (
                            <Field>
                              <FieldLabel>Base URL override</FieldLabel>
                              <Input
                                type="url"
                                spellCheck={false}
                                aria-invalid={
                                  getFieldState("anthropic.base_url", formState).invalid
                                }
                                {...form.register("anthropic.base_url", {
                                  setValueAs: (value) => value || undefined,
                                })}
                              />
                              <FieldError
                                errors={[getFieldState("anthropic.base_url", formState).error]}
                              />
                            </Field>
                          )}
                          {kind === "Gemini" && (
                            <Field>
                              <FieldLabel>Base URL override</FieldLabel>
                              <Input
                                type="url"
                                spellCheck={false}
                                aria-invalid={getFieldState("gemini.base_url", formState).invalid}
                                {...form.register("gemini.base_url", {
                                  setValueAs: (value) => value || undefined,
                                })}
                              />
                              <FieldError
                                errors={[getFieldState("gemini.base_url", formState).error]}
                              />
                            </Field>
                          )}
                          {isCompatibleKind && (
                            <>
                              <Field>
                                <FieldLabel>Path</FieldLabel>
                                <Input
                                  placeholder="/v1/chat/completions"
                                  spellCheck={false}
                                  aria-invalid={
                                    getFieldState(`${compatibleField}.path`, formState).invalid
                                  }
                                  {...form.register(`${compatibleField}.path`, {
                                    setValueAs: (value) => value || undefined,
                                  })}
                                />
                                <FieldError
                                  errors={[
                                    getFieldState(`${compatibleField}.path`, formState).error,
                                  ]}
                                />
                              </Field>
                              <Field>
                                <FieldLabel>Path prefix</FieldLabel>
                                <Input
                                  placeholder="/v1"
                                  spellCheck={false}
                                  aria-invalid={
                                    getFieldState(`${compatibleField}.path_prefix`, formState)
                                      .invalid
                                  }
                                  {...form.register(`${compatibleField}.path_prefix`, {
                                    setValueAs: (value) => value || undefined,
                                  })}
                                />
                                <FieldError
                                  errors={[
                                    getFieldState(`${compatibleField}.path_prefix`, formState)
                                      .error,
                                  ]}
                                />
                              </Field>
                              {customAuthMode === "APIKey" && (
                                <>
                                  <Field>
                                    <FieldLabel required>Authentication header</FieldLabel>
                                    <Input
                                      defaultValue="authorization"
                                      placeholder="authorization"
                                      spellCheck={false}
                                      aria-invalid={
                                        getFieldState(`${compatibleField}.auth_header`, formState)
                                          .invalid
                                      }
                                      {...form.register(`${compatibleField}.auth_header`)}
                                      aria-required="true"
                                    />
                                    <FieldError
                                      errors={[
                                        getFieldState(`${compatibleField}.auth_header`, formState)
                                          .error,
                                      ]}
                                    />
                                  </Field>
                                  <Field>
                                    <FieldLabel>Authentication prefix</FieldLabel>
                                    <Input
                                      placeholder="Bearer "
                                      spellCheck={false}
                                      aria-invalid={
                                        getFieldState(`${compatibleField}.auth_prefix`, formState)
                                          .invalid
                                      }
                                      {...form.register(`${compatibleField}.auth_prefix`)}
                                    />
                                    <FieldError
                                      errors={[
                                        getFieldState(`${compatibleField}.auth_prefix`, formState)
                                          .error,
                                      ]}
                                    />
                                  </Field>
                                </>
                              )}
                              <Field>
                                <FieldLabel>Static headers</FieldLabel>
                                <FieldDescription>
                                  Do not enter secrets in these headers.
                                </FieldDescription>
                                <div className="space-y-2">
                                  {headers.fields.map((header, index) => (
                                    <div
                                      key={header.key}
                                      className="grid grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto] gap-2"
                                    >
                                      <Input
                                        aria-label={`Header ${index + 1} name`}
                                        placeholder="x-tenant"
                                        spellCheck={false}
                                        aria-invalid={
                                          getFieldState(
                                            `${compatibleField}.headers.${index}.name`,
                                            formState
                                          ).invalid
                                        }
                                        {...form.register(
                                          `${compatibleField}.headers.${index}.name`
                                        )}
                                      />
                                      <Input
                                        aria-label={`Header ${index + 1} value`}
                                        placeholder="public-value"
                                        aria-invalid={
                                          getFieldState(
                                            `${compatibleField}.headers.${index}.value`,
                                            formState
                                          ).invalid
                                        }
                                        {...form.register(
                                          `${compatibleField}.headers.${index}.value`
                                        )}
                                      />
                                      <Button
                                        type="button"
                                        variant="destructive"
                                        size="icon-sm"
                                        aria-label={`Remove header ${index + 1}`}
                                        onClick={() => headers.remove(index)}
                                      >
                                        <Trash2 />
                                      </Button>
                                      <FieldError
                                        className="col-span-full"
                                        errors={[
                                          getFieldState(
                                            `${compatibleField}.headers.${index}.name`,
                                            formState
                                          ).error,
                                          getFieldState(
                                            `${compatibleField}.headers.${index}.value`,
                                            formState
                                          ).error,
                                        ]}
                                      />
                                    </div>
                                  ))}
                                  <Button
                                    type="button"
                                    variant="outline"
                                    size="sm"
                                    onClick={() => headers.append({ name: "", value: "" })}
                                  >
                                    <Plus /> Add header
                                  </Button>
                                  <FieldError
                                    errors={[
                                      getFieldState(`${compatibleField}.headers`, formState).error,
                                    ]}
                                  />
                                </div>
                              </Field>
                              <Controller
                                control={form.control}
                                name={`${compatibleField}.allow_private_endpoint`}
                                defaultValue={false}
                                render={({ field }) => (
                                  <Field orientation="horizontal">
                                    <div>
                                      <FieldLabel>Allow private endpoints</FieldLabel>
                                      <FieldDescription>
                                        Allow the provider URL to resolve to a private IP address.
                                      </FieldDescription>
                                    </div>
                                    <Switch
                                      checked={field.value ?? false}
                                      aria-invalid={getFieldState(field.name, formState).invalid}
                                      onCheckedChange={field.onChange}
                                    />
                                  </Field>
                                )}
                              />
                              <FieldError
                                errors={[
                                  getFieldState(
                                    `${compatibleField}.allow_private_endpoint`,
                                    formState
                                  ).error,
                                ]}
                              />
                              <Controller
                                control={form.control}
                                name={`${compatibleField}.skip_tls_verify`}
                                defaultValue={false}
                                render={({ field }) => (
                                  <Field orientation="horizontal">
                                    <div>
                                      <FieldLabel>Skip TLS verification</FieldLabel>
                                      <FieldDescription>
                                        Disable certificate verification for this provider.
                                      </FieldDescription>
                                    </div>
                                    <Switch
                                      checked={field.value ?? false}
                                      aria-invalid={getFieldState(field.name, formState).invalid}
                                      onCheckedChange={field.onChange}
                                    />
                                  </Field>
                                )}
                              />
                              <FieldError
                                errors={[
                                  getFieldState(`${compatibleField}.skip_tls_verify`, formState)
                                    .error,
                                ]}
                              />
                            </>
                          )}
                        </FieldGroup>
                      </AccordionContent>
                    </AccordionItem>
                  </Accordion>
                )}
              </FormSection>

              <FormSection
                icon={KeyRound}
                title={isSubscription ? "Subscription" : "Credentials"}
                description={
                  !isSubscription && provider
                    ? "Leave blank to keep the current credentials."
                    : undefined
                }
              >
                {isSubscription ? (
                  <div className="overflow-hidden rounded-xl border bg-card">
                    {connected ? (
                      <div role="status" className="flex items-center gap-3 bg-success/5 p-4">
                        <div className="flex size-9 shrink-0 items-center justify-center rounded-full bg-success/10 text-success">
                          <Check aria-hidden className="size-4" />
                        </div>
                        <p className="text-sm font-medium text-success">
                          Connected to {providerKindLabels[kind]}
                        </p>
                      </div>
                    ) : (
                      <>
                        <div className="flex flex-wrap items-center gap-3 bg-muted/30 p-4">
                          <div className="flex min-w-0 flex-1 items-center gap-3">
                            <div className="flex size-10 shrink-0 items-center justify-center rounded-lg border bg-background">
                              <ProviderIcon provider={catalogProvider} kind={kind} />
                            </div>
                            <div>
                              <p className="text-sm font-semibold">{providerKindLabels[kind]}</p>
                              <p className="text-xs leading-relaxed text-muted-foreground">
                                {kind === "ClaudeSubscription"
                                  ? "Only for external Claude Code and Claude Desktop agents."
                                  : "Sign in with your ChatGPT account."}
                              </p>
                            </div>
                          </div>
                          {!signingIn && (
                            <LoadingButton
                              className="ml-auto"
                              pending={subscriptionOAuth.status === "starting"}
                              pendingLabel="Connecting..."
                              type="button"
                              onClick={connectSubscription}
                              disabled={pending || subscriptionOAuth.status === "starting"}
                            >
                              {provider ? "Sign in again" : "Connect"}
                            </LoadingButton>
                          )}
                        </div>
                        {signingIn && (
                          <ol className="divide-y border-t">
                            {subscriptionOAuth.status === "challenge" && (
                              <SubscriptionStep number={1} title="Copy your one-time code">
                                <div className="inline-flex items-center gap-3 rounded-lg border bg-muted/40 px-3 py-1.5">
                                  <code className="text-base font-semibold tracking-widest">
                                    {subscriptionOAuth.userCode}
                                  </code>
                                  <CopyButton
                                    content={subscriptionOAuth.userCode}
                                    label="Copy sign-in code"
                                  />
                                </div>
                              </SubscriptionStep>
                            )}
                            <SubscriptionStep
                              number={subscriptionOAuth.status === "challenge" ? 2 : 1}
                              title={
                                subscriptionOAuth.status === "challenge"
                                  ? "Enter the code in Codex"
                                  : "Approve access in Claude"
                              }
                            >
                              <Button type="button" size="sm" variant="outline" asChild>
                                <a
                                  href={subscriptionOAuth.verificationUri}
                                  target="_blank"
                                  rel="noreferrer"
                                >
                                  {subscriptionOAuth.status === "challenge"
                                    ? "Open Codex"
                                    : "Open Claude"}
                                  <ExternalLink data-icon="inline-end" />
                                </a>
                              </Button>
                            </SubscriptionStep>
                            {subscriptionOAuth.status === "authorization" && (
                              <SubscriptionStep number={2} title="Return to AgentZ">
                                <Field data-invalid={Boolean(claudeCallbackError)}>
                                  <FieldLabel htmlFor="claude-callback">
                                    Sign-in callback URL
                                  </FieldLabel>
                                  <Input
                                    id="claude-callback"
                                    type="password"
                                    autoComplete="off"
                                    spellCheck={false}
                                    aria-invalid={Boolean(claudeCallbackError)}
                                    aria-describedby="claude-callback-help claude-callback-error"
                                    value={claudeCallback}
                                    onChange={(event) => setClaudeCallback(event.target.value)}
                                    placeholder="http://localhost:54545/callback?..."
                                  />
                                  <FieldDescription id="claude-callback-help">
                                    After approving, copy the full localhost URL from your
                                    browser&apos;s address bar.
                                  </FieldDescription>
                                  <FieldError
                                    id="claude-callback-error"
                                    errors={
                                      claudeCallbackError ? [{ message: claudeCallbackError }] : []
                                    }
                                  />
                                </Field>
                              </SubscriptionStep>
                            )}
                          </ol>
                        )}
                        {signingIn && (
                          <div className="flex flex-wrap items-center justify-end gap-2 border-t bg-muted/30 px-4 py-3">
                            {subscriptionOAuth.status === "challenge" && (
                              <p
                                role="status"
                                className="mr-auto flex items-center gap-2 text-xs text-muted-foreground"
                              >
                                <Spinner aria-hidden className="size-3" /> Waiting for Codex sign-in
                              </p>
                            )}
                            <Button
                              type="button"
                              size="sm"
                              variant="ghost"
                              disabled={pending}
                              onClick={connectSubscription}
                            >
                              Start again
                            </Button>
                            {subscriptionOAuth.status === "authorization" && (
                              <LoadingButton
                                type="button"
                                size="sm"
                                pending={pending}
                                pendingLabel="Completing sign-in..."
                                disabled={pending || !claudeCallback.trim()}
                                onClick={completeClaudeSignIn}
                              >
                                Complete sign-in
                              </LoadingButton>
                            )}
                          </div>
                        )}
                        {subscriptionOAuth.status === "error" ? (
                          <div className="border-t p-4">
                            <Alert variant="destructive">
                              <CircleAlert aria-hidden="true" />
                              <AlertTitle>Connection failed</AlertTitle>
                              <AlertDescription>{subscriptionOAuth.message}</AlertDescription>
                            </Alert>
                          </div>
                        ) : null}
                      </>
                    )}
                  </div>
                ) : null}
                {(kind === "OpenAI" ||
                  kind === "Anthropic" ||
                  kind === "Gemini" ||
                  (isCompatibleKind && customAuthMode === "APIKey") ||
                  (kind === "Azure" && azureAuthMode === "APIKey")) && (
                  <Field>
                    <FieldLabel required={!provider}>API key</FieldLabel>
                    <Input
                      type="password"
                      spellCheck={false}
                      autoComplete="new-password"
                      aria-invalid={getFieldState("credentials.api_key", formState).invalid}
                      {...form.register("credentials.api_key")}
                      aria-required={!provider}
                    />
                    <FieldError errors={[getFieldState("credentials.api_key", formState).error]} />
                  </Field>
                )}
                {kind === "VertexAI" && (
                  <ServiceAccountJsonField control={form.control} required={!provider} />
                )}
                {kind === "Bedrock" && bedrockAuthMode === "AccessKey" && (
                  <>
                    <Field>
                      <FieldLabel required={!provider}>Access key</FieldLabel>
                      <Input
                        type="password"
                        spellCheck={false}
                        autoComplete="new-password"
                        aria-invalid={getFieldState("credentials.access_key", formState).invalid}
                        {...form.register("credentials.access_key")}
                        aria-required={!provider}
                      />
                      <FieldError
                        errors={[getFieldState("credentials.access_key", formState).error]}
                      />
                    </Field>
                    <Field>
                      <FieldLabel required={!provider}>Secret key</FieldLabel>
                      <Input
                        type="password"
                        spellCheck={false}
                        autoComplete="new-password"
                        aria-invalid={getFieldState("credentials.secret_key", formState).invalid}
                        {...form.register("credentials.secret_key")}
                        aria-required={!provider}
                      />
                      <FieldError
                        errors={[getFieldState("credentials.secret_key", formState).error]}
                      />
                    </Field>
                    <Field>
                      <FieldLabel>Session token</FieldLabel>
                      <Input
                        type="password"
                        spellCheck={false}
                        autoComplete="new-password"
                        aria-invalid={getFieldState("credentials.session_token", formState).invalid}
                        {...form.register("credentials.session_token")}
                      />
                      <FieldError
                        errors={[getFieldState("credentials.session_token", formState).error]}
                      />
                    </Field>
                  </>
                )}
                {kind === "Bedrock" && bedrockAuthMode === "BearerToken" && (
                  <Field>
                    <FieldLabel required={!provider}>Bedrock API key</FieldLabel>
                    <Input
                      type="password"
                      spellCheck={false}
                      autoComplete="new-password"
                      aria-invalid={getFieldState("credentials.bearer_token", formState).invalid}
                      {...form.register("credentials.bearer_token")}
                      aria-required={!provider}
                    />
                    <FieldError
                      errors={[getFieldState("credentials.bearer_token", formState).error]}
                    />
                  </Field>
                )}
                {kind === "Azure" && azureAuthMode === "ServicePrincipal" && (
                  <>
                    <Field>
                      <FieldLabel required={!provider}>Client ID</FieldLabel>
                      <Input
                        autoComplete="off"
                        spellCheck={false}
                        aria-invalid={getFieldState("credentials.client_id", formState).invalid}
                        {...form.register("credentials.client_id")}
                        aria-required={!provider}
                      />
                      <FieldError
                        errors={[getFieldState("credentials.client_id", formState).error]}
                      />
                    </Field>
                    <Field>
                      <FieldLabel required={!provider}>Tenant ID</FieldLabel>
                      <Input
                        autoComplete="off"
                        spellCheck={false}
                        aria-invalid={getFieldState("credentials.tenant_id", formState).invalid}
                        {...form.register("credentials.tenant_id")}
                        aria-required={!provider}
                      />
                      <FieldError
                        errors={[getFieldState("credentials.tenant_id", formState).error]}
                      />
                    </Field>
                    <Field>
                      <FieldLabel required={!provider}>Client secret</FieldLabel>
                      <Input
                        type="password"
                        spellCheck={false}
                        autoComplete="new-password"
                        aria-invalid={getFieldState("credentials.client_secret", formState).invalid}
                        {...form.register("credentials.client_secret")}
                        aria-required={!provider}
                      />
                      <FieldError
                        errors={[getFieldState("credentials.client_secret", formState).error]}
                      />
                    </Field>
                  </>
                )}
                {isCompatibleKind && customAuthMode === "None" && (
                  <p className="text-sm text-muted-foreground">No credentials required.</p>
                )}
              </FormSection>

              <FormSection icon={Brain} title="Models">
                <Field
                  data-invalid={Boolean(formState.errors.models) || unavailableModels.length > 0}
                >
                  <FieldLabel htmlFor="provider-models" required>
                    Models
                  </FieldLabel>
                  <MultiSelectDropdown
                    allowCustomValues={!isSubscription}
                    disabled={isSubscription && !provider && !connected}
                    id="provider-models"
                    invalid={Boolean(formState.errors.models) || unavailableModels.length > 0}
                    options={[
                      ...new Map(
                        [...modelFields, ...suggestions].map((model) => [
                          model.id,
                          {
                            icon: Brain,
                            label:
                              model.display_name === model.id
                                ? model.id
                                : `${model.display_name} (${model.id})`,
                            value: model.id,
                          },
                        ])
                      ).values(),
                    ]}
                    placeholder="Select models"
                    searchPlaceholder={
                      isSubscription
                        ? "Search available models..."
                        : "Search or enter a model ID..."
                    }
                    emptyMessage={
                      isSubscription
                        ? "Connect your subscription to see available models."
                        : "No catalog models found. Enter a model ID."
                    }
                    value={modelFields.map((model) => model.id)}
                    onValueChangeAction={(modelIDs) => {
                      const current = form.getValues("models")
                      replaceModels(
                        modelIDs.map(
                          (modelID) =>
                            current.find((model) => model.id === modelID) ??
                            suggestions.find((model) => model.id === modelID) ?? {
                              ...blankModel,
                              id: modelID,
                              display_name: modelID,
                            }
                        )
                      )
                    }}
                    aria-describedby="provider-models-error"
                    aria-required="true"
                  />
                  <FieldError errors={[formState.errors.models]} id="provider-models-error">
                    {unavailableModels.length > 0
                      ? `Remove unavailable models before saving: ${unavailableModels.map((model) => model.id).join(", ")}`
                      : undefined}
                  </FieldError>
                </Field>
                {modelCatalog.isFetching && !connected && (
                  <p
                    aria-live="polite"
                    className="flex items-center gap-2 text-sm text-muted-foreground"
                  >
                    <Spinner />
                    Loading model catalog...
                  </p>
                )}
                {modelCatalog.isError && !connected && (
                  <Alert variant="warning">
                    <TriangleAlert aria-hidden="true" />
                    <AlertTitle>Model catalog unavailable</AlertTitle>
                    <AlertDescription>
                      <p>{modelCatalog.error.message}</p>
                      {!isSubscription && <p>You can still enter model IDs manually.</p>}
                    </AlertDescription>
                    <Button
                      type="button"
                      variant="outline"
                      aria-label="Retry model catalog"
                      disabled={modelCatalog.isFetching}
                      onClick={() => void modelCatalog.refetch()}
                    >
                      Retry
                    </Button>
                  </Alert>
                )}
                <div className="space-y-1">
                  {modelFields.map((model, index) => (
                    <div
                      key={model.key}
                      className="flex items-center gap-1 rounded-md px-2 py-1.5 hover:bg-muted/50"
                    >
                      <div className="min-w-0 flex-1">
                        <div className="truncate text-sm font-medium">{model.display_name}</div>
                        <div className="truncate text-xs text-muted-foreground">
                          <span className="font-mono">{model.id}</span>
                          <span aria-hidden> · </span>
                          <span className="tabular-nums">
                            {formatCompactNumber(model.limits.context)} context
                          </span>
                          {model.endpoints?.length ? (
                            <>
                              <span aria-hidden> · </span>
                              <span className="font-mono">{model.endpoints.join(", ")}</span>
                            </>
                          ) : null}
                        </div>
                        <FieldError
                          errors={[
                            getFieldState(`models.${index}.id`, formState).error,
                            getFieldState(`models.${index}.display_name`, formState).error,
                            getFieldState(`models.${index}.api`, formState).error,
                            getFieldState(`models.${index}.catalog_provider`, formState).error,
                            getFieldState(`models.${index}.endpoints`, formState).error,
                            ...limitFields.map(
                              (key) =>
                                getFieldState(`models.${index}.limits.${key}`, formState).error
                            ),
                            ...capabilities.map(
                              (key) =>
                                getFieldState(`models.${index}.capabilities.${key}`, formState)
                                  .error
                            ),
                            ...modalityFields.map(
                              (key) =>
                                getFieldState(`models.${index}.modalities.${key}`, formState).error
                            ),
                          ]}
                        />
                      </div>
                      {!isSubscription ? (
                        <Button
                          type="button"
                          variant="ghost"
                          size="icon-sm"
                          aria-label={`Edit ${model.display_name} metadata`}
                          onClick={() => setEditingModel(index)}
                        >
                          <Pencil />
                        </Button>
                      ) : null}
                      <Button
                        type="button"
                        variant="destructive"
                        size="icon-sm"
                        aria-label={`Remove ${model.display_name}`}
                        onClick={() => removeModel(index)}
                      >
                        <Trash2 />
                      </Button>
                    </div>
                  ))}
                  {modelFields.length === 0 && (
                    <p className="px-2 py-1.5 text-sm text-muted-foreground">
                      At least one model is required.
                    </p>
                  )}
                </div>
              </FormSection>
            </FieldGroup>
          </SheetBody>
          <SheetFooter>
            {submitError && (
              <Alert className="max-h-32 overflow-y-auto" variant="destructive">
                <CircleAlert aria-hidden="true" />
                <AlertTitle>{submitError}</AlertTitle>
                {submitErrors.length > 0 && (
                  <AlertDescription>
                    <ul className="list-disc space-y-1 pl-4">
                      {submitErrors.map((error) => (
                        <li key={error}>{error}</li>
                      ))}
                    </ul>
                  </AlertDescription>
                )}
              </Alert>
            )}
            <LoadingButton
              pending={pending}
              type="submit"
              disabled={
                pending ||
                unavailableModels.length > 0 ||
                (!provider && isSubscription && !connected)
              }
            >
              <Save data-icon="inline-start" />
              {provider ? "Save changes" : "Add provider"}
            </LoadingButton>
          </SheetFooter>
        </form>

        <ModelMetadataDialog
          form={form}
          editingModel={editingModel}
          onCloseAction={() => setEditingModel(undefined)}
        />
        <Dialog open={Boolean(impact)} onOpenChange={(next) => !next && setImpact(undefined)}>
          <DialogContent>
            <DialogHeader>
              <DialogTitle>Update shared Pool contracts?</DialogTitle>
              <DialogDescription>
                The model capabilities, data types, or limits changed. Saving will recalculate the
                listed Pools and update the listed Sandboxes and Agents.
              </DialogDescription>
            </DialogHeader>
            {impact ? (
              <div className="space-y-4 text-sm">
                <div>
                  <p className="font-medium">Pools</p>
                  <p className="text-muted-foreground">{impact.pools.join(", ")}</p>
                </div>
                <div>
                  <p className="font-medium">Sandboxes</p>
                  <p className="text-muted-foreground">
                    {impact.sandboxes.length ? impact.sandboxes.join(", ") : "None"}
                  </p>
                </div>
              </div>
            ) : null}
            <DialogFooter>
              <Button type="button" variant="outline" onClick={() => setImpact(undefined)}>
                Cancel
              </Button>
              <Button
                type="button"
                onClick={() => {
                  if (!impact) return
                  const values = impact.values
                  setImpact(undefined)
                  save(values)
                }}
              >
                Update provider
              </Button>
            </DialogFooter>
          </DialogContent>
        </Dialog>
      </SheetContent>
    </Sheet>
  )
}

function SubscriptionStep({
  number,
  title,
  children,
}: {
  number: number
  title: string
  children: React.ReactNode
}) {
  return (
    <li className="flex items-start gap-3 p-4">
      <span
        aria-hidden="true"
        className="grid size-6 shrink-0 place-items-center rounded-full bg-muted text-xs font-medium"
      >
        {number}
      </span>
      <div className="min-w-0 flex-1 space-y-2">
        <p className="text-sm leading-6 font-medium">{title}</p>
        {children}
      </div>
    </li>
  )
}

/** FormSection renders a titled block of related fields. */
function FormSection({
  icon: Icon,
  title,
  description,
  children,
}: {
  icon: React.ComponentType<{ className?: string }>
  title: string
  description?: string
  children: React.ReactNode
}) {
  return (
    <section className="space-y-4">
      <div className="flex items-start gap-2.5">
        <Icon aria-hidden className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
        <div className="min-w-0 space-y-0.5">
          <h2 className="text-sm leading-5 font-medium">{title}</h2>
          {description ? <p className="text-sm text-muted-foreground">{description}</p> : null}
        </div>
      </div>
      {children}
    </section>
  )
}

/**
 * ServiceAccountJsonField isolates the controlled JSON input's value and error
 * subscriptions while also supporting file import.
 */
function ServiceAccountJsonField({
  control,
  required,
}: {
  control: Control<InferenceProviderWriteDiscriminatorWritable>
  required: boolean
}) {
  const fileRef = React.useRef<HTMLInputElement>(null)
  const { field, fieldState } = useController({
    control,
    name: "credentials.service_account_json",
  })

  return (
    <Field data-invalid={fieldState.invalid}>
      <FieldLabel required={required}>Service account JSON</FieldLabel>
      <div className="space-y-2">
        <Textarea
          {...field}
          value={field.value ?? ""}
          className="min-h-36 font-mono text-xs"
          spellCheck={false}
          aria-invalid={fieldState.invalid}
          aria-required={required}
        />
        <input
          ref={fileRef}
          type="file"
          accept="application/json,.json"
          className="sr-only"
          aria-label="Import service account JSON"
          onChange={(event) => {
            const file = event.target.files?.[0]
            if (!file) {
              return
            }
            void file.text().then(field.onChange)
          }}
        />
        <Button type="button" variant="outline" size="sm" onClick={() => fileRef.current?.click()}>
          <Upload />
          Import JSON file
        </Button>
      </div>
      <FieldError errors={[fieldState.error]} />
    </Field>
  )
}

/**
 * ModelMetadataDialog edits one model's display name, limits, capabilities,
 * modalities, and endpoints.
 */
function ModelMetadataDialog({
  form,
  editingModel,
  onCloseAction,
}: {
  form: ReturnType<typeof useForm<InferenceProviderWriteDiscriminatorWritable>>
  editingModel?: number
  onCloseAction: () => void
}) {
  const formState = useFormState({
    control: form.control,
    name: editingModel === undefined ? undefined : `models.${editingModel}`,
    disabled: editingModel === undefined,
  })
  const { getFieldState } = form
  return (
    <Dialog
      open={editingModel !== undefined}
      onOpenChange={(value) => {
        if (!value) onCloseAction()
      }}
    >
      <DialogContent className="sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle>Model metadata</DialogTitle>
        </DialogHeader>
        {editingModel !== undefined && (
          <div className="space-y-4">
            <Field>
              <FieldLabel required>Display name</FieldLabel>
              <Input
                aria-invalid={
                  getFieldState(`models.${editingModel}.display_name`, formState).invalid
                }
                {...form.register(`models.${editingModel}.display_name`)}
                aria-required="true"
              />
              <FieldError
                errors={[getFieldState(`models.${editingModel}.display_name`, formState).error]}
              />
            </Field>
            <div className="grid grid-cols-3 gap-3">
              <Field>
                <FieldLabel required>Context</FieldLabel>
                <Input
                  type="number"
                  min={1}
                  aria-invalid={
                    getFieldState(`models.${editingModel}.limits.context`, formState).invalid
                  }
                  {...form.register(`models.${editingModel}.limits.context`, {
                    valueAsNumber: true,
                  })}
                  aria-required="true"
                />
                <FieldError
                  errors={[getFieldState(`models.${editingModel}.limits.context`, formState).error]}
                />
              </Field>
              <Field>
                <FieldLabel>Max input</FieldLabel>
                <Controller
                  control={form.control}
                  name={`models.${editingModel}.limits.input`}
                  render={({ field, fieldState }) => (
                    <Input
                      type="number"
                      min={1}
                      aria-invalid={fieldState.invalid}
                      value={field.value ?? ""}
                      onBlur={field.onBlur}
                      onChange={(event) =>
                        field.onChange(
                          event.target.value === "" ? undefined : event.target.valueAsNumber
                        )
                      }
                    />
                  )}
                />
                <FieldError
                  errors={[getFieldState(`models.${editingModel}.limits.input`, formState).error]}
                />
              </Field>
              <Field>
                <FieldLabel>Max output</FieldLabel>
                <Controller
                  control={form.control}
                  name={`models.${editingModel}.limits.output`}
                  render={({ field, fieldState }) => (
                    <Input
                      type="number"
                      min={1}
                      aria-invalid={fieldState.invalid}
                      value={field.value ?? ""}
                      onBlur={field.onBlur}
                      onChange={(event) =>
                        field.onChange(
                          event.target.value === "" ? undefined : event.target.valueAsNumber
                        )
                      }
                    />
                  )}
                />
                <FieldError
                  errors={[getFieldState(`models.${editingModel}.limits.output`, formState).error]}
                />
              </Field>
            </div>
            <Field>
              <FieldLabel>Capabilities</FieldLabel>
              <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
                {capabilities.map((capability) => (
                  <Controller
                    key={capability}
                    control={form.control}
                    name={`models.${editingModel}.capabilities.${capability}`}
                    render={({ field, fieldState }) => (
                      <label className="flex cursor-pointer items-center gap-2 rounded-md border p-2 text-sm capitalize transition-colors hover:bg-muted/50 has-data-checked:border-primary/40 has-data-checked:bg-primary/5">
                        <Checkbox
                          checked={field.value}
                          aria-invalid={fieldState.invalid}
                          onCheckedChange={(checked) => field.onChange(checked === true)}
                        />
                        {capability.replace("_", " ")}
                      </label>
                    )}
                  />
                ))}
              </div>
              <FieldError
                errors={capabilities.map(
                  (capability) =>
                    getFieldState(`models.${editingModel}.capabilities.${capability}`, formState)
                      .error
                )}
              />
            </Field>
            {(["input", "output"] as const).map((direction) => (
              <Controller
                key={direction}
                control={form.control}
                name={`models.${editingModel}.modalities.${direction}`}
                render={({ field, fieldState }) => (
                  <Field>
                    <FieldLabel className="capitalize">{direction} data types</FieldLabel>
                    <div className="grid grid-cols-3 gap-2">
                      {zInferenceModelModality.options.map((modality) => (
                        <label
                          key={modality}
                          className="flex cursor-pointer items-center gap-2 rounded-md border p-2 text-sm capitalize transition-colors hover:bg-muted/50 has-data-checked:border-primary/40 has-data-checked:bg-primary/5"
                        >
                          <Checkbox
                            checked={field.value.includes(modality)}
                            aria-invalid={fieldState.invalid}
                            onCheckedChange={(checked) =>
                              field.onChange(
                                checked === true
                                  ? [...field.value, modality]
                                  : field.value.filter((value) => value !== modality)
                              )
                            }
                          />
                          {modality}
                        </label>
                      ))}
                    </div>
                    <FieldError
                      errors={[
                        getFieldState(`models.${editingModel}.modalities.${direction}`, formState)
                          .error,
                      ]}
                    />
                  </Field>
                )}
              />
            ))}
            <Controller
              control={form.control}
              name={`models.${editingModel}.endpoints`}
              render={({ field, fieldState }) => (
                <Field>
                  <FieldLabel>Endpoints</FieldLabel>
                  <FieldDescription>
                    Leave empty for chat models. Endpoints are advertised to clients, not enforced.
                  </FieldDescription>
                  <div className="grid grid-cols-2 gap-2 sm:grid-cols-3">
                    {zInferenceModelEndpoint.options.map((endpoint) => (
                      <label
                        key={endpoint}
                        className="flex cursor-pointer items-center gap-2 rounded-md border p-2 font-mono text-xs transition-colors hover:bg-muted/50 has-data-checked:border-primary/40 has-data-checked:bg-primary/5"
                      >
                        <Checkbox
                          checked={field.value?.includes(endpoint) ?? false}
                          aria-invalid={fieldState.invalid}
                          onCheckedChange={(checked) => {
                            const endpoints = (field.value ?? []).filter(
                              (value) => value !== endpoint
                            )
                            if (checked === true) endpoints.push(endpoint)
                            field.onChange(endpoints.length ? endpoints : undefined)
                          }}
                        />
                        {endpoint}
                      </label>
                    ))}
                  </div>
                  <FieldError errors={[fieldState.error]} />
                </Field>
              )}
            />
          </div>
        )}
        <DialogFooter>
          <Button
            onClick={async () => {
              if (editingModel !== undefined && (await form.trigger(`models.${editingModel}`))) {
                onCloseAction()
              }
            }}
          >
            Done
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
