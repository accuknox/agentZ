"use client"

import type { PromptInputMessage } from "@/components/ai-elements/prompt-input"
import type { ProviderModelItem } from "@/data/types"
import { guessTimeZone } from "@/lib/format"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import {
  listChatInputs,
  submitChatInput,
  updateChatInput,
  type ChatInput,
  type ChatInputRequest,
  type ChatInputs,
  type ChatInputUpdate,
} from "@/lib/gateway/client"
import { createAgentOpencodeClient } from "@/lib/opencode/client"
import { opencodeErrorMessage } from "@/lib/opencode/errors"
import type { SessionInfo } from "@opencode/client"
import { queryOptions, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useRef, useState, type RefObject } from "react"
import { toast } from "sonner"
import { v4 as uuidv4 } from "uuid"
import { uploadChatAttachments } from "./attachments"
import type { AgentReady } from "./delivery"
import { sessionDrafts, withDraftLock, type SessionDraft } from "./drafts"
import { updateSessionInfo, useSessionRemoved } from "./use-opencode-chat"

export type CreateSession = (input: {
  text: string
  model: ProviderModelItem
  onProgress: (status: string) => void
}) => Promise<SessionInfo>

// Opens a new chat's session without sending a message, for tools beside it.
export type SessionStarter = RefObject<(() => Promise<string>) | null>

export type SendMessageInput = PromptInputMessage & {
  draft?: Pick<SessionDraft, "scope" | "id"> & { submission: PromptInputMessage }
  agent?: SessionInfo["agent"]
  model?: ProviderModelItem
  sessionID?: string
  variant?: string
  delivery: ChatInputRequest["delivery"]
}

export type PendingSubmission = {
  id: string
  input: SendMessageInput
  progress?: string
  accepted?: boolean
}
type InputChange = {
  item: ChatInput
  action: ChatInputUpdate["action"]
  content?: ChatInputUpdate["content"]
}
export type UpdateInput = (change: InputChange) => Promise<ChatInput>
type PreparedInput = NonNullable<SessionDraft["prepared"]>

function chatInputsOptions(workspaceId: string, agentName: string, sessionID?: string) {
  return queryOptions({
    queryKey: ["chatInputs", workspaceId, agentName, sessionID] as const,
    queryFn: async ({ signal }) => {
      if (!sessionID) throw new Error("Chat has not been created")
      const result = await listChatInputs({
        signal,
        baseUrl: await getGatewayBaseURL(),
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
        path: { agentName, sessionId: sessionID },
      })
      if (result.error) throw new Error(result.error.message)
      return result.data
    },
    // Workspace events reconcile mutations immediately. Keep fast recovery
    // while work is queued and a slower fallback for missed idle notifications.
    refetchInterval: (query) =>
      query.state.data?.remote?.connected === false ||
      query.state.data?.stopping ||
      query.state.data?.steps_active ||
      query.state.data?.items.some((item) => item.state === "queued" || item.state === "sending")
        ? 2_000
        : 30_000,
    refetchIntervalInBackground: false,
  })
}

export function useOpencodeSend(
  agentName: string,
  workspaceId: string,
  sessionID: string | undefined,
  onSessionCreated: ((sessionID: string) => void) | undefined,
  createSession: CreateSession | undefined,
  agentReady: () => Promise<AgentReady>
) {
  const queryClient = useQueryClient()
  const [pendingSessionID, setPendingSessionID] = useState<string>()
  const resolvedSessionID = sessionID ?? pendingSessionID
  const createdSession = useRef(sessionID)
  const [creationStarted, setCreationStarted] = useState(false)
  const promoted = useRef(Boolean(sessionID))
  const submission = useRef<Promise<void>>(Promise.resolve())
  const [pending, setPending] = useState<PendingSubmission[]>([])
  const options = chatInputsOptions(workspaceId, agentName, resolvedSessionID)
  const queueKey = options.queryKey
  const removed = useSessionRemoved(agentName, workspaceId, resolvedSessionID)
  const queue = useQuery({ ...options, enabled: Boolean(resolvedSessionID) && !removed })
  const owner = queryClient.getQueryCache().find({ queryKey: queueKey, exact: true })
  // Navigation keeps the same cached query. Logout or deletion removes it, and
  // a late response must not recreate that private state.
  const ownerGone = () =>
    queryClient.getQueryCache().find({ queryKey: queueKey, exact: true }) !== owner
  const abort = useMutation({
    mutationKey: ["chatStop", workspaceId, agentName, resolvedSessionID],
    mutationFn: async () => {
      if (!resolvedSessionID) throw new Error("Chat has not been created")
      const client = await createAgentOpencodeClient(agentName, workspaceId)
      try {
        await client.session.interrupt({ sessionID: resolvedSessionID })
      } catch (error) {
        if (!ownerGone()) {
          await queryClient.invalidateQueries({ queryKey: queueKey, refetchType: "none" })
          const saved = await queryClient.fetchQuery(options)
          if (saved.stopping || saved.remote?.stopped_at) return saved
        }
        throw new Error(opencodeErrorMessage(error, "Could not stop the run"))
      }
      if (ownerGone()) return { items: [], stopping: false, steps_active: false }
      void queryClient.invalidateQueries({ queryKey: queueKey, refetchType: "none" })
      return queryClient.fetchQuery(options)
    },
    onError: (error) => {
      toast.error("Stop isn't confirmed yet", { description: error.message })
      if (!ownerGone()) void queryClient.invalidateQueries({ queryKey: queueKey })
    },
  })
  const update = useMutation({
    mutationFn: async ({ item, action, content }: InputChange) => {
      if (!resolvedSessionID) throw new Error("Chat has not been created")
      await queryClient.cancelQueries({ queryKey: queueKey, exact: true })
      const result = await updateChatInput({
        baseUrl: await getGatewayBaseURL(),
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
        path: { agentName, sessionId: resolvedSessionID, inputId: item.id },
        body: { revision: item.revision, action, content },
      })
      if (result.error) throw new Error(result.error.message)
      if (ownerGone()) return result.data
      queryClient.setQueryData<ChatInputs>(
        queueKey,
        (current) =>
          current && {
            ...current,
            items: current.items.flatMap((entry) => {
              if (entry.id !== item.id || entry.revision > result.data.revision) return [entry]
              return result.data.state === "removed" ? [] : [result.data]
            }),
          }
      )
      return result.data
    },
    onSettled: () => queryClient.invalidateQueries({ queryKey: queueKey }),
  })
  async function openSession(
    { model, variant }: AgentReady,
    text: string,
    onProgress: (progress: string) => void
  ) {
    if (!model) throw new Error("No model is available")
    setCreationStarted(true)
    let session: SessionInfo
    if (createSession) session = await createSession({ text, model, onProgress })
    else {
      const client = await createAgentOpencodeClient(agentName, workspaceId)
      session = await client.session
        .create({ model: { id: model.modelID, providerID: model.providerID, variant } })
        .catch((error) => {
          throw new Error(opencodeErrorMessage(error, "Could not create chat"))
        })
    }
    if (ownerGone()) return
    await updateSessionInfo(queryClient, agentName, workspaceId, session)
    createdSession.current = session.id
    return session.id
  }
  function promote(id: string) {
    if (promoted.current) return
    promoted.current = true
    onSessionCreated?.(id)
  }
  async function startSession() {
    const previous = submission.current
    const next = Promise.withResolvers<void>()
    submission.current = next.promise
    await previous
    try {
      const id = createdSession.current ?? (await openSession(await agentReady(), "", () => {}))
      if (!id) throw new Error("Chat closed before it opened")
      if (!sessionID) setPendingSessionID(id)
      promote(id)
      return id
    } catch (error) {
      setCreationStarted(false)
      throw error
    } finally {
      next.resolve()
    }
  }
  const send = useMutation({
    mutationFn: async ({ id: requestID, input }: PendingSubmission) => {
      const previous = submission.current
      const next = Promise.withResolvers<void>()
      submission.current = next.promise
      await previous
      try {
        if (ownerGone()) return
        if (!input.text.trim() && !input.files.length) throw new Error("Message cannot be empty")
        const preparedKey = ["chatPreparedInput", workspaceId, agentName, requestID] as const
        const stored = input.draft && sessionDrafts.get(input.draft.scope, input.draft.id)
        const prepared = stored?.agentName === agentName ? stored.prepared : undefined
        let request =
          prepared?.body.id === requestID && prepared.sessionID === input.sessionID
            ? prepared
            : queryClient.getQueriesData<PreparedInput>({ queryKey: preparedKey })[0]?.[1]
        let id = request?.sessionID ?? input.sessionID ?? createdSession.current
        const ready = id && input.model ? input : await agentReady()
        const { model, variant } = input.model ? input : ready
        if (!model) throw new Error("No model is available")
        if (!id) {
          id = await openSession({ model, variant }, input.text, (progress) =>
            setPending((current) =>
              current.map((item) => (item.id === requestID ? { ...item, progress } : item))
            )
          )
          if (!id) return
        }
        createdSession.current = id
        if (input.draft) sessionDrafts.update(input.draft.scope, input.draft.id, { sessionID: id })
        if (!sessionID) setPendingSessionID(id)
        if (!request) {
          const attachments = await uploadChatAttachments(agentName, workspaceId, id, input.files)
          if (ownerGone()) return
          request = {
            sessionID: id,
            body: {
              id: requestID,
              delivery: input.delivery,
              content: {
                text: input.text.trim(),
                skills: input.skills,
                attachments,
                agent: input.agent,
                variant,
                model: { modelID: model.modelID, providerID: model.providerID },
                time_zone: guessTimeZone(),
              },
            },
          }
          // The exact body must survive navigation. Re-uploading an attachment
          // changes its path and would conflict with an accepted request ID.
          const requestKey = [...preparedKey, id]
          queryClient.setQueryData(requestKey, request)
          if (input.draft) {
            sessionDrafts.update(input.draft.scope, input.draft.id, { prepared: request })
            await sessionDrafts.flush(input.draft.scope, input.draft.id)
            if (ownerGone()) return
          }
        }
        const target = chatInputsOptions(workspaceId, agentName, id)
        const before = queryClient.getQueryState(target.queryKey)?.dataUpdatedAt
        const result = await submitChatInput({
          baseUrl: await getGatewayBaseURL(),
          headers: { "X-AgentZ-Workspace-ID": workspaceId },
          path: { agentName, sessionId: request.sessionID },
          body: request.body,
        })
        if (result.error) throw new Error(result.error.message)
        queryClient.removeQueries({ queryKey: preparedKey })
        if (ownerGone()) return
        const current = queryClient.getQueryState<ChatInputs>(target.queryKey)
        const existing = current?.data?.items.find((item) => item.id === result.data.id)
        // A poll or another tab can observe removal or a newer revision before
        // this acknowledgement arrives. Re-read instead of resurrecting it.
        if (
          current?.dataUpdatedAt !== before &&
          (!existing || existing.revision > result.data.revision)
        ) {
          // Admission has succeeded. Event-driven refreshes may cancel each
          // other, but must not turn an accepted send into a failed draft.
          await queryClient.invalidateQueries({ queryKey: target.queryKey, exact: true })
        } else {
          queryClient.setQueryData<ChatInputs>(target.queryKey, (current) => ({
            remote: current?.remote,
            stopping: current?.stopping ?? false,
            steps_active: current?.steps_active ?? false,
            items: [
              ...(current?.items ?? []).filter((item) => item.id !== result.data.id),
              ...(result.data.state === "delivered" || result.data.state === "removed"
                ? []
                : [result.data]),
            ],
          }))
        }
        promote(id)
        return result.data
      } finally {
        next.resolve()
      }
    },
    onError: () =>
      toast.error("Delivery isn’t confirmed", {
        description: "Your draft is still here. Retry to check delivery.",
      }),
  })
  async function sendMessage(input: SendMessageInput) {
    const id = input.requestID ?? uuidv4()
    const item = { id, input }
    // Paint the local turn in the same commit that clears the composer, before
    // acquiring the cross-tab lock or starting any network work.
    setPending((current) => [...current, item])
    const { draft } = input
    const submit = async () => {
      if (draft) sessionDrafts.update(draft.scope, draft.id, { submission: draft.submission })
      const result = await send.mutateAsync(item)
      if (draft && sessionDrafts.get(draft.scope, draft.id)?.prepared?.body.id === id)
        sessionDrafts.update(draft.scope, draft.id, { submission: undefined, prepared: undefined })
      return result
    }
    let accepted = false
    try {
      const result = await (draft && !sessionID ? withDraftLock(draft, submit) : submit())
      accepted = result?.delivery === "steer" && result.state !== "removed" && !result.error
    } finally {
      setPending((current) =>
        accepted
          ? current.map((entry) =>
              entry.id === id ? { ...entry, accepted: true, progress: undefined } : entry
            )
          : current.filter((entry) => entry.id !== id)
      )
    }
  }

  return {
    creationStarted,
    startSession,
    resolvedSessionID,
    abortMessage: abort.mutateAsync,
    hasSession: Boolean(resolvedSessionID),
    // A persisted stop holds sending, but must still allow cancellation retries.
    canStop: !abort.isPending,
    stopSaved: queue.isSuccess && queue.isFetchedAfterMount && queue.data.stopping,
    remote: queue.isSuccess && queue.isFetchedAfterMount ? queue.data.remote : undefined,
    stepsActive: queue.data?.steps_active,
    canSubmit: !abort.isPending && !queue.data?.stopping,
    isStopping: abort.isPending || queue.data?.stopping === true,
    sendMessage,
    setPending,
    pending,
    sendState: pending.some((entry) => !entry.accepted) ? ("submitted" as const) : undefined,
    queue: queue.isSuccess ? queue.data.items : [],
    queueError: queue.error?.message,
    queueLoaded: queue.isSuccess,
    updateInput: update.mutateAsync,
  }
}
