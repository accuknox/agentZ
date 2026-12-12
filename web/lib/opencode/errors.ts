import type { GuardrailError } from "@/lib/gateway/client"

import { ClientError, type SessionStructuredError } from "@opencode/client"

function describeGuardrailError({ code, message, guardrail: context }: GuardrailError) {
  if (code === "guardrail_unavailable" || context.reason === "checker_error") {
    return { body: message, guardrail: true, label: "Guardrail checker unavailable" }
  }

  const scopes = {
    instructions: "System instructions",
    conversation: context.phase === "request" ? "Chat messages" : "Assistant response",
    toolArguments: "Tool inputs",
    toolResults: "Tool results",
  }
  const scope =
    context.matchedScope ?? (context.scopes.length === 1 ? context.scopes[0] : undefined)
  let content = context.phase === "request" ? "Model request" : "Model response"
  if (scope) content = scopes[scope]
  const policy = context.policyName || context.policyId
  const label = policy
    ? `${content} blocked by policy named ${JSON.stringify(policy)}`
    : `${content} blocked by policy`
  return { body: context.message, guardrail: true, label }
}

const guardrailScopes = new Set(["instructions", "conversation", "toolArguments", "toolResults"])

function record(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null
    ? (value as Record<string, unknown>)
    : undefined
}

function guardrailError(value: unknown): GuardrailError | undefined {
  const error = record(value)
  const context = record(error?.guardrail)
  if (
    !error ||
    !context ||
    (error.code !== "content_policy_violation" && error.code !== "guardrail_unavailable") ||
    typeof error.message !== "string" ||
    (context.phase !== "request" && context.phase !== "response") ||
    typeof context.message !== "string" ||
    !Array.isArray(context.scopes) ||
    !context.scopes.every((scope) => guardrailScopes.has(scope)) ||
    (context.matchedScope !== undefined && !guardrailScopes.has(context.matchedScope as string))
  ) {
    return undefined
  }
  return error as GuardrailError
}

// Provider bodies and messages are often plain text rather than JSON.
function json(text: string): unknown {
  try {
    return JSON.parse(text)
  } catch {
    return undefined
  }
}

// OpenCode clients throw declared HTTP errors with their message and
// transport failures as ClientError, whose text is not user facing.
export function opencodeErrorMessage(error: unknown, fallback: string): string {
  return error instanceof Error && !(error instanceof ClientError) && error.message
    ? error.message
    : fallback
}

// Declared OpenCode errors (bad request, unauthorized, not found) and a
// gateway denial mean the caller cannot read the session. Anything else is
// transient. OpenCode clients only report the status of undeclared responses.
export function opencodeUnavailable(error: unknown): boolean {
  if (error instanceof ClientError) return record(error.cause)?.status === 403
  return error instanceof Error
}

// What a person can do about a provider error. The provider's own message
// addresses whoever wrote the request, so it only becomes the detail. Keep in
// sync with internal/controller/workflowrun/reconciler.go.
const providerFailures = new Map([
  [
    "provider.auth",
    {
      label: "Provider refused access",
      body: "The model provider refused access. Check the provider's credentials in Inference providers and that the Agent's sandbox allows this model.",
    },
  ],
  [
    "provider.invalid-request",
    {
      label: "Provider rejected the request",
      body: "The model provider rejected the request. The model may not support it, or the provider's settings in Inference providers may be wrong.",
    },
  ],
  [
    "provider.rate-limit",
    {
      label: "Provider rate limit",
      body: "The model provider is limiting requests. Wait a moment, then try again.",
    },
  ],
  [
    "provider.quota",
    {
      label: "Provider quota exceeded",
      body: "The model provider account is out of quota or credit. Check its plan or billing with the provider.",
    },
  ],
  [
    "provider.transport",
    {
      label: "Provider unreachable",
      body: "Couldn't reach the model provider. Check its base URL in Inference providers and that the endpoint is up.",
    },
  ],
  [
    "provider.timeout",
    {
      label: "Provider timed out",
      body: "The model provider took too long to respond. Try again.",
    },
  ],
  [
    "provider.internal",
    {
      label: "Provider error",
      body: "The model provider failed while handling the request. Try again shortly.",
    },
  ],
  [
    "provider.invalid-output",
    {
      label: "Unreadable provider response",
      body: "The model provider sent a response that couldn't be read. Try again or choose another model.",
    },
  ],
  [
    "provider.unknown",
    {
      label: "Provider error",
      body: "The model provider failed unexpectedly. Try again, or check the provider in Inference providers.",
    },
  ],
])

const providerNotFound = {
  label: "Model or endpoint not found",
  body: "The model provider has no endpoint or model at its configured address. Check the provider's base URL and model ID in Inference providers.",
}

// Step and execution failures carry a structured error discriminated by type.
// Every variant gets a stable label. Provider wording stays in the detail.
export function describeMessageError(error: SessionStructuredError): {
  body: string
  detail?: string
  guardrail?: boolean
  label: string
} {
  switch (error.type) {
    case "aborted":
      return { body: error.message || "Run stopped", label: "Interrupted" }
    case "output-limit":
      return { body: "Response exceeded the model output limit", label: "Output limit hit" }
    case "provider.content-filter":
      return {
        body: error.message || "Blocked by provider safety filter",
        label: "Content filtered",
      }
  }

  // The inference gateway rejects a request with a GuardrailRejection body.
  if (error.response) {
    const rejection = guardrailError(record(json(error.response.body))?.error)
    if (rejection) return describeGuardrailError(rejection)
  }
  if (error.type.startsWith("provider.")) {
    const failure = error.status === 404 ? providerNotFound : providerFailures.get(error.type)
    // OpenCode already words the remaining provider errors for people.
    if (!failure)
      return { body: error.message || "The provider rejected the request", label: "Provider error" }
    // Only a provider's answer is detail, because transport errors name in-cluster hosts.
    return error.status === undefined
      ? failure
      : { ...failure, detail: `HTTP ${error.status}: ${error.message}` }
  }

  // A rejected stream carries the GuardrailError serialized in its message.
  const streamed = guardrailError(json(error.message))
  if (streamed) return describeGuardrailError(streamed)
  return { body: error.message || "An unexpected error occurred", label: "Session error" }
}
