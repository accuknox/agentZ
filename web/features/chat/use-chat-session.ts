import type { AgentReadiness } from "@/components/agent-readiness"
import { type PromptInputController } from "@/components/ai-elements/prompt-input"
import { authClient } from "@/lib/auth-client"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import {
  type ChatSessionPreference,
  listChatBackground,
  updateChatSessionPreference,
} from "@/lib/gateway/client"
import { describeMessageError } from "@/lib/opencode/errors"
import { agentzMetadata } from "@/lib/opencode/metadata"
import type { SessionInfo, SessionMessageInfo } from "@opencode/client"
import { queryOptions, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useEffect, useRef, useState } from "react"
import { toast } from "sonner"
import { type ChatProps } from "./chat"
import type { ChatScope } from "./chat-context"
import { type ChatDraft } from "./chat-input"
import { sessionActivityOptions, turnActivity } from "./session-activity"
import { sessionDrafts } from "./drafts"
import { useFileWorkspace } from "./file-workspace-store"
import { chatSessionWatchOptions, threadStateOptions } from "./thread"
import { useOpencodeChat, useSessionRemoved } from "./use-opencode-chat"

export type ChatHistory = {
  messages: SessionMessageInfo[]
  session?: SessionInfo
  undelivered: string[]
  textByPart: Record<string, string>
}
export type HistoryPaging = {
  hasEarlierMessages: boolean
  isLoadingEarlier: boolean
  loadEarlier: () => Promise<void>
}

export function useChatDraft({
  workspaceId,
  agentName,
  sessionId,
  draftId,
  initialMessage,
  createSession,
  onSessionCreated,
}: ChatScope &
  Pick<ChatProps, "draftId" | "initialMessage" | "createSession" | "onSessionCreated">) {
  const queryClient = useQueryClient()
  const composerRef = useRef<PromptInputController | null>(null)

  const { browserContext, clearBrowserContext } = useFileWorkspace()
  useEffect(() => {
    if (!browserContext || browserContext.sessionId !== sessionId) return
    const composer = composerRef.current
    if (!composer) return
    const current = composer.getMessage()
    const file = browserContext.image
    const files = [...current.files]
    if (file) {
      files.push({
        source: "local",
        type: "file",
        file,
        filename: file.name,
        mediaType: file.type,
        size: file.size,
        url: URL.createObjectURL(file),
      })
    }
    composer.setMessage({
      ...current,
      text: [current.text, browserContext.text].filter(Boolean).join("\n\n"),
      files,
    })
    clearBrowserContext()
  }, [browserContext, clearBrowserContext, sessionId])

  const { data: authSession } = authClient.useSession()

  const draftKey = [
    "chatDraft",
    workspaceId,
    agentName,
    authSession?.user.id,
    sessionId ?? draftId ?? "new",
  ]
  const draftMessage = queryClient.getQueryData<ChatDraft>(draftKey) ?? initialMessage

  const promoteDraft = (id: string) => {
    // Carry unsent input into the session draft scope on promotion.
    const nextDraftKey = [...draftKey.slice(0, -1), id]
    queryClient.setQueryData(nextDraftKey, composerRef.current?.getMessage())
    if (draftId && authSession && !createSession) {
      sessionDrafts.remove(`${authSession.user.id}:${workspaceId}`, draftId)
    }
    onSessionCreated?.(id)
  }
  return { composerRef, user: authSession?.user, draftKey, draftMessage, promoteDraft }
}

export function useBackgroundTasks(
  workspaceId: string,
  agentName: string,
  resolvedSessionID: string | undefined,
  coding: boolean,
  messages: SessionMessageInfo[]
) {
  const removed = useSessionRemoved(agentName, workspaceId, resolvedSessionID)
  const enabled = Boolean(resolvedSessionID) && !coding && !removed
  const background = useQuery(
    queryOptions({
      queryKey: ["chatBackground", workspaceId, agentName, resolvedSessionID],
      enabled,
      queryFn: async ({ signal }) => {
        if (!resolvedSessionID) throw new Error("Chat has not been created")
        const result = await listChatBackground({
          signal,
          baseUrl: await getGatewayBaseURL(),
          headers: { "X-AgentZ-Workspace-ID": workspaceId },
          path: { agentName, sessionId: resolvedSessionID },
        })
        if (result.error) throw new Error(result.error.message)
        return result.data
      },
      refetchInterval: (query) =>
        query.state.data?.some((item) => !item.completed) ? 1_000 : 60_000,
    })
  )
  // A delivery stays hidden until classified, and a step result resumes the
  // conversation live. Read each new delivery's classification at once.
  const unclassified = messages
    .filter(
      (message) =>
        message.type === "synthetic" &&
        agentzMetadata.parse(message.metadata)["agentz.dev/input-id"] !== undefined &&
        !background.data?.some((item) => item.message_id === message.id)
    )
    .map((message) => message.id)
    .join()
  const { refetch } = background
  useEffect(() => {
    if (enabled && unclassified) void refetch()
  }, [enabled, unclassified, refetch])

  return background.data
}

export function useRememberAgent(
  workspaceId: string,
  userId: string | undefined,
  chatPreferences?: ChatSessionPreference
) {
  const queryClient = useQueryClient()
  const preferenceKey = ["chatSessionPreference", workspaceId, userId] as const
  const rememberAgent = useMutation({
    mutationFn: async ({
      next,
    }: {
      next: ChatSessionPreference
      previous: ChatSessionPreference
    }) => {
      const result = await updateChatSessionPreference({
        baseUrl: await getGatewayBaseURL(),
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
        body: next,
      })
      if (result.error) throw result.error
      return result.data
    },
    onError: (_, { next, previous }) => {
      if (queryClient.getQueryData(preferenceKey) !== next) return
      queryClient.setQueryData(preferenceKey, previous)
      toast.error("Could not remember the selected agent")
    },
    onSuccess: (saved, { next }) => {
      if (queryClient.getQueryData(preferenceKey) !== next) return
      queryClient.setQueryData(preferenceKey, saved)
    },
    scope: { id: `chat-preferences:${workspaceId}` },
  })

  return (name: string) => {
    const previous =
      queryClient.getQueryData<ChatSessionPreference>(preferenceKey) ?? chatPreferences
    if (!previous) return
    const next = { ...previous, last_agent_name: name }
    queryClient.setQueryData(preferenceKey, next)
    rememberAgent.mutate({ next, previous })
  }
}

export function useChatHistory(
  { workspaceId, agentName, sessionId }: ChatScope,
  resolvedSessionID: string | undefined,
  userId: string | undefined,
  readiness: AgentReadiness,
  stepsActive = false
) {
  const live = readiness.kind === "idle"
  const threadUserId = userId ?? ""
  const removed = useSessionRemoved(agentName, workspaceId, sessionId)
  const thread = useQuery({
    ...threadStateOptions(workspaceId, agentName, sessionId ?? "", threadUserId),
    enabled: Boolean(sessionId && userId) && !removed,
    // Cached transcripts show only after a fresh access check from this open.
    refetchOnMount: "always",
  })
  const accessConfirmed = Boolean(thread.data) && thread.isFetchedAfterMount
  const {
    activeSubagents,
    blocked,
    hasEarlierMessages,
    isLoadingEarlier,
    isRefreshingHistory,
    loadError,
    isBusy,
    isPending,
    loadEarlier,
    loaded,
    messages,
    pending: undelivered,
    permissionRequest,
    formRequest,
    previewPending,
    reconnectStream,
    reload,
    retry,
    session,
    sessionUnavailable,
    streamError,
    textByPart,
    transcriptShown,
    waitingForSteps,
  } = useOpencodeChat(agentName, workspaceId, resolvedSessionID, userId, {
    live,
    accessConfirmed,
  })
  // The pane holds while the reads that choose between transcript and wake
  // view settle, so neither flashes. Once woken here, the wake view stays
  // until the conversation opens.
  const [wokeHere, setWokeHere] = useState(false)
  let pane: "transcript" | "hold" | "wake" = "transcript"
  if (sessionId && !live) {
    const settling =
      readiness.kind === "unknown" ||
      (!thread.isFetchedAfterMount && !thread.isError) ||
      previewPending
    if (settling) pane = "hold"
    else if (!transcriptShown) pane = "wake"
  } else if (live && wokeHere && !transcriptShown && !sessionUnavailable && !loadError) {
    pane = "wake"
  }
  if (pane === "wake" && !wokeHere) setWokeHere(true)
  const statusShown =
    pane === "wake" || (!live && (sessionId ? transcriptShown : readiness.kind !== "unknown"))

  useEffect(() => {
    const id = `chat:${agentName}:${sessionId ?? "new"}:history-error`
    if (!loadError || !live) return

    toast.error("Couldn't load this chat", {
      action: { label: "Retry", onClick: reload },
      duration: Infinity,
      id,
    })
    return () => {
      toast.dismiss(id)
    }
  }, [agentName, live, loadError, reload, sessionId])

  useEffect(() => {
    const id = `chat:${agentName}:${sessionId ?? "new"}:stream-error`
    if (!streamError || !live) return

    toast.error("Live updates paused", {
      action: { label: "Reconnect", onClick: reconnectStream },
      duration: Infinity,
      id,
    })
    return () => {
      toast.dismiss(id)
    }
  }, [agentName, live, reconnectStream, sessionId, streamError])

  useEffect(() => {
    const id = `chat:${agentName}:${sessionId ?? "new"}:retry`
    if (!retry) return

    toast.warning(`Retrying turn (attempt ${retry.attempt})`, {
      description: describeMessageError(retry.error).label,
      duration: Infinity,
      id,
    })
    return () => {
      toast.dismiss(id)
    }
  }, [agentName, sessionId, retry])

  useQuery({
    ...chatSessionWatchOptions(workspaceId, threadUserId),
    enabled: Boolean(sessionId && threadUserId),
    notifyOnChangeProps: [],
  })

  const last = messages.at(-1)
  const { activity, waitingReason } = turnActivity({
    reconnecting: Boolean(streamError),
    approval: Boolean(permissionRequest),
    input: Boolean(formRequest),
    retrying: Boolean(retry),
    subagents: activeSubagents,
    steps: Boolean(waitingForSteps || (!isBusy && stepsActive)),
    busy: isBusy,
    outcome: last?.type === "idle" ? last.outcome : session?.outcome,
  })
  const queryClient = useQueryClient()
  useEffect(() => {
    if (!resolvedSessionID || !live || !loaded || !session) return
    queryClient.setQueryData(
      sessionActivityOptions(workspaceId, agentName, resolvedSessionID).queryKey,
      activity
    )
  }, [activity, agentName, live, loaded, queryClient, resolvedSessionID, session, workspaceId])

  return {
    history: { session, messages, undelivered, textByPart } satisfies ChatHistory,
    paging: { hasEarlierMessages, isLoadingEarlier, loadEarlier } satisfies HistoryPaging,
    requests: { permissionRequest, formRequest },
    lockedOut: Boolean(thread.data?.locked && !thread.data.is_participant),
    pane,
    statusShown,
    waitingReason,
    blocked,
    isBusy,
    isPending,
    loaded,
    sessionUnavailable,
    refreshing: isRefreshingHistory,
    historyFailed: Boolean(loadError),
  }
}
