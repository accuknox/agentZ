import { NextResponse, type NextRequest } from "next/server"
import { getSessionCookie } from "better-auth/cookies"
import { signInURL } from "@/lib/sign-in-redirect"
import { legacyWorkflowURL } from "@/lib/workflow-routes"

/**
 * proxy is the Next.js 16 request gate. It checks for a session cookie on
 * every matched navigation and redirects to /signin if absent. This catches
 * the no-cookie case (logged out, expired) at the boundary.
 *
 * Revoked sessions (cookie present but DB session deleted) are caught by
 * the GatewayUnauthorizedError flow in the error interceptors.
 *
 * Server Function POSTs bypass the cookie redirect because a 307 response
 * is handled awkwardly by the fetch layer. Their actions enforce access at
 * the data boundary. Next.js validates action IDs against its manifest.
 */
export function proxy(request: NextRequest) {
  const path = request.nextUrl.pathname
  if (
    path === "/api/mcp" ||
    path === "/api/inference/v1" ||
    path.startsWith("/api/inference/v1/")
  ) {
    const gatewayURL = process.env.INTERNAL_GATEWAY_BASE_URL ?? process.env.GATEWAY_BASE_URL
    if (!gatewayURL) {
      return NextResponse.json(
        {
          error: {
            message: "Delegated access is unavailable.",
            type: "service_unavailable",
            param: null,
            code: "service_unavailable",
          },
        },
        { status: 503 }
      )
    }
    return NextResponse.rewrite(new URL(`${path}${request.nextUrl.search}`, gatewayURL))
  }
  if (request.headers.has("next-action")) {
    if (request.method !== "POST") {
      return new NextResponse("Invalid Server Action request", { status: 400 })
    }
    return NextResponse.next()
  }

  const workflowURL = legacyWorkflowURL(request.nextUrl)
  if (workflowURL) return NextResponse.redirect(new URL(workflowURL, request.url))

  if (getSessionCookie(request)) {
    const requestHeaders = new Headers(request.headers)
    requestHeaders.set("x-agentz-pathname", `${request.nextUrl.pathname}${request.nextUrl.search}`)
    requestHeaders.set("x-agentz-visit-start", new Date().toISOString())
    return NextResponse.next({ request: { headers: requestHeaders } })
  }

  const returnTo = `${request.nextUrl.pathname}${request.nextUrl.search}`
  return NextResponse.redirect(new URL(signInURL({ returnTo }), request.url))
}

export const config = {
  matcher: [
    "/api/mcp",
    "/api/inference/v1/:path*",
    {
      source: "/((?!_next/static|_next/image|.*\\..*).*)",
      has: [{ type: "header", key: "next-action" }],
    },
    "/((?!join|signin|signup|oauth/authorize|api/auth|api/mcp|api/inference|_next/static|_next/image|.*\\..*).*)",
  ],
}
