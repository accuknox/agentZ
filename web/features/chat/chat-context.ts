import { createContext, useContext } from "react"

export type ChatScope = { workspaceId: string; agentName: string; sessionId?: string }
export type ChatIdentity = ChatScope & { userID?: string; coding: boolean }
export const ChatContext = createContext<ChatIdentity | null>(null)
export function useChatContext() {
  const chat = useContext(ChatContext)
  if (!chat) throw new Error("Chat controls must be inside Chat")
  return chat
}

export const ChatHeaderContext = createContext<HTMLDivElement | null>(null)
