"use client"

import { useState } from "react"
import { useCredentialStatus } from "@/features/credentials/use-credential-status"
import type { GuardrailActionScope } from "@/features/guardrails/actions"
import { browserCall, unwrap } from "@/lib/gateway/call"
import {
  getGuardrailConnectionCredential,
  getGuardrailConnectionReplacement,
  type Credential,
} from "@/lib/gateway/client"

/**
 * useConnectionCredential follows submitted credentials until the cluster uses them or
 * they are dismissed. name is unset while they create the provider.
 */
export function useConnectionCredential(scope: GuardrailActionScope, name?: string) {
  const [submitted, setSubmitted] = useState<Credential>()
  const status = useCredentialStatus(
    ["guardrail-credential", scope, name],
    submitted,
    (credentialId, signal) => {
      const call = browserCall(scope, signal)
      return unwrap<Credential>(
        name === undefined
          ? getGuardrailConnectionCredential({ ...call, path: { credentialId } })
          : getGuardrailConnectionReplacement({ ...call, path: { name, credentialId } })
      )
    }
  )
  return { ...status, setSubmitted }
}
