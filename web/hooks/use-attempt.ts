"use client"

import { useRef } from "react"

/**
 * useAttempt returns the ID of the current attempt to save a draft. An unchanged draft
 * keeps its ID, so saving again resolves the earlier request. reset ends the attempt
 * once its outcome is known, so the next save is new.
 */
export function useAttempt() {
  const attempt = useRef<{ draft: string; id: string } | undefined>(undefined)
  function id(draft: unknown) {
    const snapshot = JSON.stringify(draft)
    if (attempt.current?.draft !== snapshot) {
      attempt.current = { draft: snapshot, id: crypto.randomUUID() }
    }
    return attempt.current.id
  }
  id.reset = () => {
    attempt.current = undefined
  }
  return id
}

export const unconfirmedSave =
  "Save unconfirmed. Your draft is still here. Save again to check whether it was saved."

/** A save that failed with one of these may have been applied, so its retry keeps the attempt. */
export const unconfirmedSaveCodes = new Set([
  "network_error",
  "unexpected_response",
  "configuration_unavailable",
])
