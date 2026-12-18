import { NextResponse, type NextRequest } from "next/server"
import { getSessionCookie } from "better-auth/cookies"
import { signInURL } from "@/lib/sign-in-redirect"

/**
 * proxy is the Next.js 16 request gate. It checks for a session cookie on
 * every matched request and redirects to /signin if absent, or answers 401
 * for API routes. This catches the no-cookie case (logged out, expired) at
 * the boundary.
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
  if (path.startsWith("/auth/connect/")) {
    const baseURL = process.env.OPENCODE_BASE_URL
    if (!baseURL) return new NextResponse(null, { status: 404 })
    const base = new URL(baseURL)
    const port = base.port || (base.protocol === "https:" ? "443" : "80")
    const host = (request.headers.get("host") ?? request.nextUrl.host).toLowerCase()
    if (host !== base.host && host !== `${base.hostname}:${port}`) {
      return new NextResponse(null, { status: 404 })
    }
    return NextResponse.next()
  }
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

  if (getSessionCookie(request)) {
    const requestHeaders = new Headers(request.headers)
    requestHeaders.set("x-agentz-pathname", `${request.nextUrl.pathname}${request.nextUrl.search}`)
    requestHeaders.set("x-agentz-visit-start", new Date().toISOString())
    return NextResponse.next({ request: { headers: requestHeaders } })
  }

  if (path.startsWith("/api/")) {
    return NextResponse.json({ message: "Unauthorized" }, { status: 401 })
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
