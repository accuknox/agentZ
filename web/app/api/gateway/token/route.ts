import { NextResponse } from "next/server"
import { currentGatewayAuthToken } from "@/lib/gateway/auth"
import { GatewayUnauthorizedError, OrganizationAccessError } from "@/lib/gateway/errors"

/**
 * GET returns a freshly minted gateway bearer token for one browser API call.
 */
export async function GET(request: Request): Promise<Response> {
  try {
    const params = new URL(request.url).searchParams
    const workspaceId = params.get("workspace_id")
    const organizationId = params.get("organization_id")
    if (workspaceId !== null && (workspaceId.length === 0 || workspaceId.length > 128)) {
      return NextResponse.json({ message: "Invalid Workspace" }, { status: 400 })
    }
    if (organizationId !== null && (organizationId.length === 0 || organizationId.length > 128)) {
      return NextResponse.json({ message: "Invalid Organization" }, { status: 400 })
    }
    return NextResponse.json(
      {
        token: await currentGatewayAuthToken(workspaceId ?? undefined, organizationId ?? undefined),
      },
      {
        headers: {
          "Cache-Control": "no-store",
        },
      }
    )
  } catch (error) {
    if (error instanceof OrganizationAccessError) {
      return NextResponse.json({ message: error.message }, { status: 403 })
    }
    if (error instanceof GatewayUnauthorizedError) {
      return NextResponse.json({ message: "Unauthorized" }, { status: 401 })
    }

    throw error
  }
}
