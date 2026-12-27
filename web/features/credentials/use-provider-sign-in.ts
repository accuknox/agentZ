"use client"

import * as React from "react"
import type { OAuthStart } from "@/data/oauth"
import type { GatewayScope } from "@/lib/gateway/call"
import { submitAuthorizationClientAction } from "./authorization-actions"
import { type ExpectedCredential, sealCredential, SealError } from "./seal"

export type ManualClient = { client_id: string; client_secret: string }

export type SignInStart = Extract<OAuthStart, { status: "oauth_pending" } | { error: unknown }>

/**
 * useProviderSignIn starts an OAuth sign-in. For a customer cluster it encrypts a manually
 * registered client in the browser first. Starting again after a lost response repeats the
 * same sign-in.
 */
export function useProviderSignIn(scope: GatewayScope) {
  const attempt = React.useRef<{ draft: string; id: string } | undefined>(undefined)

  return async function signIn({
    client,
    draft,
    expected,
    start,
  }: {
    client?: ManualClient
    /** Compared in memory only, to tell a retry from a new sign-in. */
    draft: string
    /** Set for a customer cluster, whose client must be encrypted for these settings. */
    expected?: ExpectedCredential
    /** Receives the client only for Hosted. An empty one announces that it will follow. */
    start: (id: string, client?: Partial<ManualClient>) => Promise<OAuthStart>
  }): Promise<SignInStart> {
    if (attempt.current?.draft !== draft) attempt.current = { draft, id: crypto.randomUUID() }
    const { id } = attempt.current
    try {
      let result = await start(id, expected && client ? {} : client)
      if ("prepared" in result) {
        if (!client || !expected) {
          return {
            error: { code: "oauth_failed", message: "Enter a client ID and client secret." },
          }
        }
        const envelope = await sealCredential({
          credential: client,
          expected,
          prepared: result.prepared,
        })
        result = await submitAuthorizationClientAction(scope, id, envelope)
      }
      if ("prepared" in result) {
        return { error: { code: "oauth_failed", message: "The sign-in could not be started." } }
      }
      // Whatever happens in the popup ends this sign-in, so the next one is new.
      const repeatable =
        "error" in result && ["internal_error", "cluster_unavailable"].includes(result.error.code)
      if (!repeatable) attempt.current = undefined
      return result
    } catch (error) {
      if (error instanceof SealError) {
        attempt.current = undefined
        return { error: { code: "encryption_failed", message: error.message } }
      }
      return {
        error: {
          code: "response_lost",
          message: "The response was lost. Try again to continue the same sign-in.",
        },
      }
    }
  }
}
