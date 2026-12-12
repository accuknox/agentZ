import { useMutation, useQueryClient } from "@tanstack/react-query"
import { use, useRef, useState } from "react"
import { toast } from "sonner"
import { threadStateOptions } from "@/features/chat/thread"
import {
  chatGoneToastId,
  sessionInfoQueryOptions,
  removeSessionState,
} from "@/features/chat/use-opencode-chat"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import {
  updateChatSession,
  type UpdateChatSessionRequest,
  type ChatSession,
} from "@/lib/gateway/client"
import {
  chatDeletionSource,
  chatSessionKeys,
  removeChatSessionFromCache,
  SessionContext,
} from "./session-queries"

export function useSessionActions(session: ChatSession, pinned: boolean) {
  const { userId, workspaceId } = use(SessionContext)!
  const [confirmingDelete, setConfirmingDelete] = useState(false)
  const queryClient = useQueryClient()
  async function onDeleted() {
    toast.success("Chat deleted", {
      id: chatGoneToastId(workspaceId, session.agent_name, session.session_id),
    })
    await removeSessionState(queryClient, session.agent_name, workspaceId, session.session_id)
    await removeChatSessionFromCache(queryClient, workspaceId, session)
    const channel = new BroadcastChannel(`chatSessionDeletion:${workspaceId}`)
    channel.postMessage({
      agent_name: session.agent_name,
      session_id: session.session_id,
      source: chatDeletionSource,
    } satisfies Pick<ChatSession, "agent_name" | "session_id"> & { source: string })
    channel.close()
    setConfirmingDelete(false)

    void queryClient.invalidateQueries({ queryKey: chatSessionKeys.workspace(workspaceId) })
  }
  const [renaming, setRenaming] = useState(false)
  const [title, setTitle] = useState(session.title)
  const renameCancelledRef = useRef(false)
  const renameRequestedRef = useRef(false)
  const [snoozeTimes, setSnoozeTimes] = useState<{ label: string; at: Date }[]>([])
  const edit = useMutation({
    mutationFn: async (change: UpdateChatSessionRequest) => {
      const result = await updateChatSession({
        baseUrl: await getGatewayBaseURL(),
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
        path: { agentName: session.agent_name, sessionId: session.session_id },
        body:
          "pinned" in change || "locked" in change
            ? { ...change, expected_version: session.state.version }
            : change,
      })
      if (result.error) throw new Error(result.error.message)
    },
    onSuccess: async (_, change) => {
      setRenaming(false)
      // SSE may already have populated the destination before this acknowledgement.
      if ("shelf" in change && !pinned)
        await removeChatSessionFromCache(queryClient, workspaceId, session, change.shelf)
      const { title } = change
      if (title)
        queryClient.setQueryData(
          sessionInfoQueryOptions(session.agent_name, workspaceId, session.session_id).queryKey,
          (info) => info && { ...info, title }
        )
    },
    onError: (error) => toast.error(error.message),
    onSettled: (_, _error, change) => {
      const stateChange = "pinned" in change || "locked" in change
      const refresh = Promise.all([
        queryClient.invalidateQueries(
          { queryKey: chatSessionKeys.workspace(workspaceId) },
          { cancelRefetch: !stateChange }
        ),
        stateChange
          ? queryClient.invalidateQueries(
              {
                queryKey: threadStateOptions(
                  workspaceId,
                  session.agent_name,
                  session.session_id,
                  userId
                ).queryKey,
              },
              { cancelRefetch: false }
            )
          : undefined,
      ])
      // The new title stays on screen until the list shows it.
      return stateChange || change.title ? refresh : undefined
    },
  })
  return {
    confirmingDelete,
    setConfirmingDelete,
    queryClient,
    onDeleted,
    renaming,
    setRenaming,
    title,
    setTitle,
    renameCancelledRef,
    renameRequestedRef,
    snoozeTimes,
    setSnoozeTimes,
    edit,
  }
}
