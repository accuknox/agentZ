import type {
  CompatibleProviderConfig,
  OpenAiProviderConfig,
  InferenceProvider,
  InferenceProviderWriteDiscriminatorWritable,
} from "@/lib/gateway/client"

type Provider = Extract<InferenceProviderWriteDiscriminatorWritable, { credentials: unknown }>

function endpoint(c: OpenAiProviderConfig) {
  return {
    baseURL: c.base_url || undefined,
    allowPrivateEndpoint: c.allow_private_endpoint || undefined,
    skipTLSVerify: c.skip_tls_verify || undefined,
  }
}

function compatible(c: CompatibleProviderConfig) {
  return {
    ...endpoint(c),
    path: c.path || undefined,
    pathPrefix: c.path_prefix || undefined,
    formats: c.formats?.length ? c.formats : undefined,
    authMode: c.auth_mode,
    authHeader: c.auth_header || undefined,
    authPrefix: c.auth_prefix || undefined,
    headers: c.headers?.length ? c.headers : undefined,
  }
}

function destination(p: Provider) {
  switch (p.kind) {
    case "OpenAICompatible":
      return { openAICompatible: compatible(p.openai_compatible) }
    case "AnthropicCompatible":
      return { anthropicCompatible: compatible(p.anthropic_compatible) }
    case "OpenAI":
      return { openAI: endpoint(p.openai) }
    case "Anthropic":
      return { anthropic: endpoint(p.anthropic) }
    case "Gemini":
      return { gemini: endpoint(p.gemini) }
    case "VertexAI":
      return { vertexAI: p.vertex_ai }
    case "Bedrock":
      return { bedrock: { region: p.bedrock.region, authMode: p.bedrock.auth_mode } }
    case "Azure":
      return {
        azure: {
          authMode: p.azure.auth_mode,
          resourceName: p.azure.resource_name,
          resourceType: p.azure.resource_type,
          apiVersion: p.azure.api_version,
          project: p.azure.project || undefined,
        },
      }
  }
}

export function providerSubmission(values: Provider, original?: InferenceProvider) {
  const spec = {
    createdByUserID: "",
    lastModifiedByUserID: "",
    catalogProvider: values.catalog_provider,
    displayName: values.display_name,
    kind: values.kind,
    ...destination(values),
    models: values.models.map((m) => ({
      id: m.id,
      displayName: m.display_name,
      capabilities: {
        attachment: m.capabilities.attachment,
        reasoning: m.capabilities.reasoning,
        temperature: m.capabilities.temperature,
        toolCall: m.capabilities.tool_call,
      },
      modalities: {
        input: m.modalities.input,
        output: m.modalities.output.length ? m.modalities.output : undefined,
      },
      limits: { ...m.limits, output: m.limits.output || undefined },
      endpoints: m.endpoints?.length ? m.endpoints : undefined,
      api: m.api,
      catalog: m.catalog_provider ? { provider: m.catalog_provider } : undefined,
    })),
  }
  const first =
    !original ||
    (original.kind === "OpenAICompatible" && original.openai_compatible.auth_mode === "None") ||
    (original.kind === "AnthropicCompatible" && original.anthropic_compatible.auth_mode === "None")
  return {
    credential: values.credentials,
    settings: { ...values, credentials: {} },
    expected: {
      kind: "inference_provider",
      purpose: first ? ("create" as const) : ("replace" as const),
      configuration: {
        ...(original ? { name: original.id } : {}),
        spec: JSON.parse(JSON.stringify(spec)),
      },
    },
  }
}
