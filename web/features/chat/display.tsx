"use client"

import { createContext, use, useLayoutEffect, useState, type ReactNode } from "react"
import type { Workspace } from "@/lib/gateway/client"
import type { UserPreferences } from "@/data/user-preferences"

// Keep workspace policy independent of the lazily loaded transcript renderer.
export const ChatActivityContext = createContext(true)

// A scalar context keeps typing and modifier changes out of workspace policy.
export const ChatFollowUpContext = createContext<UserPreferences["followUpBehavior"]>("steer")

// Shown chats count themselves so the sidebar can switch chats in place. Next hides cached
// routes with Activity, which runs layout effect cleanups, so hidden chats do not count.
function visibleChatRegistry() {
  let count = 0
  return {
    add() {
      count++
      return () => {
        count--
      }
    },
    any: () => count > 0,
  }
}

const VisibleChatsContext = createContext(visibleChatRegistry())

export function useRegisterVisibleChat() {
  const visibleChats = use(VisibleChatsContext)
  useLayoutEffect(() => visibleChats.add(), [visibleChats])
}

export function useHasVisibleChat() {
  return use(VisibleChatsContext).any
}

export function ChatActivityProvider({
  workspaceType,
  showReasoningAndTools,
  followUpBehavior,
  children,
}: Pick<UserPreferences, "showReasoningAndTools" | "followUpBehavior"> & {
  workspaceType: Workspace["type"]
  children: ReactNode
}) {
  const [visibleChats] = useState(visibleChatRegistry)
  return (
    <ChatActivityContext value={workspaceType === "coding" || showReasoningAndTools}>
      <ChatFollowUpContext value={followUpBehavior}>
        <VisibleChatsContext value={visibleChats}>{children}</VisibleChatsContext>
      </ChatFollowUpContext>
    </ChatActivityContext>
  )
}
