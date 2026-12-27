"use client"

import * as React from "react"
import type { Credential, Error as GatewayError, PreparedCredential } from "@/lib/gateway/client"
import { type ExpectedCredential, sealCredential, SealError } from "./seal"

type Failure = { error: GatewayError }

/** Each request carries only public settings and the ID of this attempt. */
export type SealedActions<Settings> = {
  prepare: (id: string, settings: Settings) => Promise<{ prepared: PreparedCredential } | Failure>
  submit: (id: string, envelope: string) => Promise<{ credential: Credential } | Failure>
}

export type SealedInput<Settings> = {
  credential: unknown
  expected: ExpectedCredential
  settings: Settings
}

export type SealedResult =
  | { credential: Credential; warning?: PreparedCredential["warning"]; error?: undefined }
  | { error: GatewayError }

type Attempt = {
  /** Compared in memory only, to tell a retry from a new value. */
  input: string
  id: string
  prepared?: PreparedCredential
  envelope?: string
}

const lostResponse: GatewayError = {
  code: "response_lost",
  message: "The response was lost. Save again to check it. The same value is not saved twice.",
}

// The outcome of these is unknown or unchanged, so saving again must repeat the request.
const repeatable = new Set([
  "cluster_unavailable",
  "internal_error",
  "network_error",
  "unexpected_response",
])

/**
 * createSealedSubmission returns a function that encrypts a credential in the browser and
 * submits it. Saving again after a lost response repeats the exact same request.
 */
export function createSealedSubmission<Settings>() {
  let attempt: Attempt | undefined

  return async function save(
    { prepare, submit }: SealedActions<Settings>,
    { credential, expected, settings }: SealedInput<Settings>
  ): Promise<SealedResult> {
    const input = JSON.stringify([settings, credential])
    if (attempt?.input !== input) attempt = { id: crypto.randomUUID(), input }
    const current = attempt

    function fail(error: GatewayError): Failure {
      if (!repeatable.has(error.code)) attempt = undefined
      return { error }
    }

    try {
      if (!current.envelope) {
        const result = await prepare(current.id, settings)
        if ("error" in result) return fail(result.error)
        current.prepared = result.prepared
        current.envelope = await sealCredential({
          credential,
          expected,
          prepared: result.prepared,
        })
      }
      const result = await submit(current.id, current.envelope)
      if ("error" in result) return fail(result.error)
      attempt = undefined
      return { credential: result.credential, warning: current.prepared?.warning }
    } catch (error) {
      if (error instanceof SealError) {
        return fail({ code: "encryption_failed", message: error.message })
      }
      return { error: lostResponse }
    }
  }
}

/** useSealedSubmission keeps one attempt for as long as its form is open. */
export function useSealedSubmission<Settings>(actions: SealedActions<Settings>) {
  const [save] = React.useState(() => createSealedSubmission<Settings>())
  return (input: SealedInput<Settings>) => save(actions, input)
}
