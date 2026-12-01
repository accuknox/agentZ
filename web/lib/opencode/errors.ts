import { zGuardrailError, zGuardrailRejection } from "@/lib/gateway/client/zod.gen"
import type { GuardrailError } from "@/lib/gateway/client"

import { ClientError, type SessionStructuredError } from "@opencode/client"
import { z } from "zod"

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
  const content = scope
    ? scopes[scope]
    : context.phase === "request"
      ? "Model request"
      : "Model response"
  const policy = context.policyName || context.policyId
  const label = policy
    ? `${content} blocked by policy named ${JSON.stringify(policy)}`
    : `${content} blocked by policy`
  return { body: context.message, guardrail: true, label }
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

const unexpectedStatus = z.object({ status: z.number() })

// OpenCode clients only report the status of undeclared responses, such as a
// gateway denial.
export function opencodeStatus(error: unknown): number | undefined {
  return error instanceof ClientError
    ? unexpectedStatus.safeParse(error.cause).data?.status
    : undefined
}

// Declared OpenCode errors (bad request, unauthorized, not found) and a
// gateway denial mean the caller cannot read the session; anything else is
// transient.
export function opencodeUnavailable(error: unknown): boolean {
  if (error instanceof ClientError) return opencodeStatus(error) === 403
  return error instanceof Error
}

// Step and execution failures carry a structured error discriminated by type.
// Keep the provider detail while giving every variant a stable label.
export function describeMessageError(error: SessionStructuredError | undefined): {
  body: string
  guardrail?: boolean
  label: string
} {
  if (!error) return { body: "An unexpected error occurred", label: "Session error" }

  switch (error.type) {
    case "aborted":
      return { body: error.message || "Run stopped", label: "Interrupted" }
    case "provider.auth":
      return { body: error.message || "Check provider credentials", label: "Authentication failed" }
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
    const rejection = zGuardrailRejection.safeParse(json(error.response.body))
    if (rejection.success) return describeGuardrailError(rejection.data.error)
  }
  if (error.type.startsWith("provider.")) {
    return {
      body: error.message || "The provider rejected the request",
      label: error.status ? `Provider error ${error.status}` : "Provider error",
    }
  }

  // A rejected stream carries the GuardrailError serialized in its message.
  const streamed = zGuardrailError.safeParse(json(error.message))
  if (streamed.success) return describeGuardrailError(streamed.data)
  return { body: error.message || "An unexpected error occurred", label: "Session error" }
}
