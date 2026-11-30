import { zGuardrailError, zGuardrailRejection } from "@/lib/gateway/client/zod.gen"
import type { GuardrailError } from "@/lib/gateway/client"

import { ClientError, type SessionStructuredError } from "@opencode/client"
import { z } from "zod"

function describeGuardrailError(
  error: Pick<GuardrailError, "code" | "message"> & Partial<Pick<GuardrailError, "guardrail">>
) {
  const context = error.guardrail
  const unavailable = error.code === "guardrail_unavailable" || context?.reason === "checker_error"
  if (unavailable) {
    return { body: error.message, guardrail: true, label: "Guardrail checker unavailable" }
  }
  if (!context) return { body: "", guardrail: true, label: error.message || "Blocked by policy" }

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

  if (error.response) {
    let body: unknown
    try {
      body = JSON.parse(error.response.body)
    } catch {
      // A provider may return plain text instead of a JSON error.
    }
    const rejection = zGuardrailRejection
      .transform((value) => value.error)
      .or(zGuardrailError.omit({ type: true }).partial({ guardrail: true }))
      .safeParse(body)
    if (rejection.success) return describeGuardrailError(rejection.data)
  }
  if (error.type.startsWith("provider.")) {
    return {
      body: error.message || "The provider rejected the request",
      label: error.status ? `Provider error ${error.status}` : "Provider error",
    }
  }

  // Stream errors arrive serialized in the message without a response body.
  let body: unknown
  try {
    body = JSON.parse(error.message)
  } catch {
    // Other messages are ordinary text.
  }
  const streamed = zGuardrailError
    .partial({ guardrail: true })
    .or(zGuardrailError.omit({ guardrail: true }))
    .safeParse(body)
  if (streamed.success) return describeGuardrailError(streamed.data)
  return { body: error.message || "An unexpected error occurred", label: "Session error" }
}
