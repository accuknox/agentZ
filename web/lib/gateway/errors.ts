import type { Error as GatewayError } from "@/lib/gateway/client"

/** gatewayErrorInterceptor keeps transport failures readable by API consumers. */
export function gatewayErrorInterceptor(error: unknown, response?: Response): GatewayError {
  // A generated response type cannot guarantee that a proxy returns API JSON.
  if (error instanceof OrganizationAccessError) return { code: error.code, message: error.message }
  if (isGatewayError(error)) return error

  if (!response) {
    return {
      code: "network_error",
      message: "Could not reach the server. Check your connection and try again.",
    }
  }

  return {
    code: "unexpected_response",
    message: `The server returned an unexpected response (HTTP ${response.status}). Try again.`,
  }
}

function isGatewayError(value: unknown): value is GatewayError {
  if (typeof value !== "object" || value === null) return false
  const { code, message } = value as Record<string, unknown>
  return (
    typeof code === "string" && code !== "" && typeof message === "string" && message.trim() !== ""
  )
}

/**
 * GATEWAY_UNAUTHORIZED is the error message that survives the Server Action
 * boundary. instanceof is unreliable there (errors are reconstructed as plain
 * Error on the client), so client interceptors match on error.message ===
 * GATEWAY_UNAUTHORIZED instead.
 */
export const GATEWAY_UNAUTHORIZED = "GATEWAY_UNAUTHORIZED" as const

/**
 * GatewayUnauthorizedError is thrown from currentGatewayAuthToken when
 * the session is missing or revoked, instead of calling redirect().
 * redirect() throws NEXT_REDIRECT, which the hey-api SDK's request()
 * try/catch swallows. This error is converted back to a redirect() by
 * the error interceptor (which runs inside the SDK's catch, so its
 * throw escapes cleanly).
 */
export class GatewayUnauthorizedError extends Error {
  constructor() {
    super(GATEWAY_UNAUTHORIZED)
    this.name = "GatewayUnauthorizedError"
  }
}

export class OrganizationAccessError extends Error {
  readonly code = "forbidden"

  constructor() {
    super("Organization access is unavailable")
  }
}
