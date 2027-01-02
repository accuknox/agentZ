"use server"

import "server-only"
import * as z from "zod"
import { gatewayAction } from "@/data/gateway"
import { startedAuthorization, type OAuthStart } from "@/data/oauth"
import type { GatewayScope } from "@/lib/gateway/call"
import { submitAuthorizationClient } from "@/lib/gateway/client"
import { zSubmitCredentialRequest } from "@/lib/gateway/client/zod.gen"

/** Relays an encrypted OAuth client, then continues the sign-in it belongs to. */
export async function submitAuthorizationClientAction(
  scope: GatewayScope,
  id: string,
  envelope: string
): Promise<OAuthStart> {
  const { data, error } = await gatewayAction(
    scope,
    zSubmitCredentialRequest.extend({ id: z.uuid() }),
    { envelope, id },
    "The encrypted client is invalid",
    [],
    (call, { envelope, id }) =>
      submitAuthorizationClient({ ...call, path: { authorizationId: id }, body: { envelope } })
  )
  return error ? { error } : startedAuthorization(scope, data)
}
