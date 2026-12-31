import "server-only"

import { headers } from "next/headers"
import { redirect } from "next/navigation"
import { scopeHeaders, type GatewayScope } from "@/lib/gateway/call"
import { createClient, type Client } from "@/lib/gateway/client/client"
import { currentGatewayAuthToken, privateGatewayAuthToken } from "@/lib/gateway/auth"
import { gatewayErrorInterceptor, GatewayUnauthorizedError } from "@/lib/gateway/errors"
import { serverGatewayBaseURL } from "@/lib/gateway/server-base-url"
import { signInURL } from "@/lib/sign-in-redirect"

let client: Client | undefined

function serverClient(): Client {
  if (client) return client
  client = createClient({ baseUrl: serverGatewayBaseURL() })
  client.interceptors.error.use(async (error, response) => {
    if (error instanceof GatewayUnauthorizedError) {
      redirect(signInURL({ error: "session_expired" }))
    }

    const gatewayError = gatewayErrorInterceptor(error, response)
    if (gatewayError.code === "tenant_not_ready") {
      const pathname = (await headers()).get("x-agentz-pathname")
      const [, root, orgSlug] = pathname?.split("/") ?? []
      if (root === "orgs" && orgSlug) {
        redirect(`/orgs/${orgSlug}/setting-up`)
      }
    }

    return gatewayError
  })

  return client
}

export type ServerCall<Scope> = {
  auth: () => Promise<string>
  client: Client
  headers: Scope extends string ? { "X-AgentZ-Workspace-ID": string } : TargetHeaders
}

/** Selects the customer cluster that holds an organization resource. */
export type TargetHeaders =
  { "X-AgentZ-Workspace-ID"?: undefined; "X-AgentZ-Installation-ID": string } | undefined

export function serverCall(): ServerCall<undefined>
export function serverCall<Scope extends string | undefined>(
  workspaceId: Scope,
  organizationId?: string
): ServerCall<Scope>
export function serverCall<Scope extends Partial<GatewayScope>>(
  scope: Scope
): ServerCall<Scope["workspaceId"]>
export function serverCall(scope?: string | Partial<GatewayScope>, orgId?: string) {
  const { workspaceId, organizationId, installationId } =
    typeof scope === "object" ? scope : { workspaceId: scope, organizationId: orgId }
  return {
    auth: () => currentGatewayAuthToken(workspaceId, organizationId),
    client: serverClient(),
    headers: scopeHeaders(workspaceId, installationId),
  }
}

/** privateCall is serverCall for "use cache: private" scopes. See getPrivateOrganizationSession. */
export function privateCall<Scope extends string | undefined>(
  workspaceId: Scope,
  organizationId?: string,
  installationId?: string
) {
  return {
    ...serverCall({ workspaceId, organizationId, installationId }),
    auth: () => privateGatewayAuthToken(workspaceId, organizationId),
  }
}
