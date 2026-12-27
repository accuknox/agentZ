"use client"

import { useRef } from "react"

/**
 * useAttempt returns the ID of the current attempt to save a draft. An unchanged draft
 * keeps its ID, so saving again resolves the earlier request.
 */
export function useAttempt() {
  const attempt = useRef<{ draft: string; id: string } | undefined>(undefined)
  return (draft: unknown) => {
    const snapshot = JSON.stringify(draft)
    if (attempt.current?.draft !== snapshot) {
      attempt.current = { draft: snapshot, id: crypto.randomUUID() }
    }
    return attempt.current.id
  }
}

export const unconfirmedSave =
  "Save unconfirmed. Your draft is still here. Save again to check whether it was saved."
