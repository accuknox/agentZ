import "server-only"
import { getEnv } from "@/lib/env"
import { gatewayBaseURL } from "@/lib/gateway/base-url"

/**
 * serverGatewayBaseURL returns the server-side gateway origin.
 */
export function serverGatewayBaseURL(): string {
  const rawInternalGatewayBaseURL = process.env.INTERNAL_GATEWAY_BASE_URL?.trim()
  if (rawInternalGatewayBaseURL) {
    const internalGatewayBaseURL = new URL(rawInternalGatewayBaseURL)
    if (
      internalGatewayBaseURL.protocol !== "http:" &&
      internalGatewayBaseURL.protocol !== "https:"
    ) {
      throw new Error("INTERNAL_GATEWAY_BASE_URL must use http or https")
    }

    return internalGatewayBaseURL.origin
  }

  return gatewayBaseURL()
}

/**
 * serverWebBaseURL returns the public web origin used for server-side callback
 * URLs (e.g. MCP OAuth redirects).
 */
export function serverWebBaseURL(): string {
  return new URL(getEnv().BETTER_AUTH_URL).origin
}
