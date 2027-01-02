"use client"

import type {
  FormInfo,
  OpenCodeEvent,
  PermissionRequest,
  SessionActiveOutput,
  SessionInboxInfo,
  SessionInfo,
  SessionMessageAssistant,
  SessionMessageAssistantReasoning,
  SessionMessageAssistantText,
  SessionMessageAssistantTool,
  SessionMessageInfo,
} from "@opencode/client"
import {
  infiniteQueryOptions,
  queryOptions,
  useInfiniteQuery,
  useQuery,
  useQueryClient,
  type QueryClient,
  type Query,
  type InfiniteData,
} from "@tanstack/react-query"
import { useCallback, useEffectEvent, useEffect, useMemo, useRef, useState } from "react"
import { createAgentOpencodeClient } from "@/lib/opencode/client"
import { follow } from "@/lib/stream"
import { opencodeErrorMessage, opencodeUnavailable } from "@/lib/opencode/errors"
import { sessionReads, useSessionDeletion, sessionDeletion } from "./session-deletion"
import { backgroundActivity, sessionActivityOptions } from "./session-activity"
import { chatCache } from "./cache"
import { browserQueryOptions } from "./browser-query"

type SessionMessagePage = {
  cursor?: string
  // Pages are chronological. Only the newest page carries the inbox.
  inbox: SessionInboxInfo[]
  messages: SessionMessageInfo[]
  revision: number
}

type SessionMessagePageParam = {
  cursor?: string
  limit: number
}

const historyMessagePageSize = 200
let historyRevision = 0

type ChatStore = {
  messages: SessionMessageInfo[]
  // Admitted prompts wait here until OpenCode delivers them into the turn.
  inbox: SessionInboxInfo[]
}

type HitlStore = {
  forms: FormInfo[]
  permissions: PermissionRequest[]
  sessions: Pick<SessionInfo, "id" | "parentID">[]
}

const emptyChatStore: ChatStore = { inbox: [], messages: [] }
const emptyHitlStore: HitlStore = { forms: [], permissions: [], sessions: [] }

function deriveSessionIsBusy(messages: SessionMessageInfo[], active: boolean | undefined) {
  // OpenCode owns the lifecycle. Message state only bridges bootstrap before
  // the first status snapshot arrives.
  if (active !== undefined) return active
  const last = messages.at(-1)
  if (!last) return false
  if (last.type === "user" || last.type === "synthetic") return true
  return last.type === "assistant" && last.time.completed === undefined
}

// OpenCode names a message created by an event after it (SessionMessage.ID.fromEvent
// in @opencode/schema, which the client bundles privately rather than exports).
const eventMessageID = (eventID: string) => eventID.replace(/^evt_/, "msg_")

function inboxMessage(item: SessionInboxInfo, created: number): SessionMessageInfo | undefined {
  if (item.type === "user") return { ...item.payload, id: item.id, type: "user", time: { created } }
  if (item.type === "synthetic")
    return { ...item.payload, id: item.id, type: "synthetic", time: { created } }
  return undefined
}

function editAssistant(
  store: ChatStore,
  messageID: string,
  edit: (assistant: SessionMessageAssistant) => SessionMessageAssistant
): ChatStore {
  const index = store.messages.findIndex((message) => message.id === messageID)
  const message = store.messages[index]
  if (message?.type !== "assistant") return store
  return { ...store, messages: store.messages.with(index, edit(message)) }
}

// Text and reasoning events carry their ordinal among the message's items of that kind.
type ContentRef = { assistantMessageID: string; ordinal?: number }

function editContent<T extends Content>(
  store: ChatStore,
  { assistantMessageID, ordinal = -1 }: ContentRef,
  match: (item: Content) => item is T,
  edit: (item: T) => T
): ChatStore {
  return editAssistant(store, assistantMessageID, (assistant) => {
    const items = assistant.content.filter(match)
    const item = items.at(ordinal) ?? items.at(-1)
    if (!item) return assistant
    const index = assistant.content.lastIndexOf(item)
    return { ...assistant, content: assistant.content.with(index, edit(item)) }
  })
}

// History read after a reconnect can already hold an item that a queued event starts.
function startContent(
  store: ChatStore,
  { assistantMessageID, ordinal = 0 }: ContentRef,
  match: (item: Content) => boolean,
  item: Content
): ChatStore {
  return editAssistant(store, assistantMessageID, (assistant) =>
    assistant.content.filter(match).length > ordinal
      ? assistant
      : { ...assistant, content: [...assistant.content, item] }
  )
}

type Content = SessionMessageAssistant["content"][number]
const textItem = (item: Content): item is SessionMessageAssistantText => item.type === "text"
const reasoningItem = (item: Content): item is SessionMessageAssistantReasoning =>
  item.type === "reasoning"
const toolItem =
  (id: string) =>
  (item: Content): item is SessionMessageAssistantTool =>
    item.type === "tool" && item.id === id

function editActive(
  store: ChatStore,
  edit: (assistant: SessionMessageAssistant) => SessionMessageAssistant
): ChatStore {
  const active = store.messages.findLast(
    (message) => message.type === "assistant" && !message.time.completed
  )
  return active ? editAssistant(store, active.id, edit) : store
}

function appendMessage(store: ChatStore, message: SessionMessageInfo): ChatStore {
  if (store.messages.some((item) => item.id === message.id)) return store
  return { ...store, messages: [...store.messages, message] }
}

const runningCompaction = (message: SessionMessageInfo) =>
  message.type === "compaction" && message.status === "running"

const idleOutcomes = {
  "session.execution.succeeded": "succeeded",
  "session.execution.failed": "failed",
  "session.execution.interrupted": "interrupted",
} as const

// applyEvent mirrors OpenCode's message projector for one session, so live
// events and history reads converge on the same transcript.
export function applyEvent(store: ChatStore, event: OpenCodeEvent): ChatStore {
  switch (event.type) {
    case "session.inbox.enqueued": {
      const item = {
        ...event.data.item,
        id: event.data.inboxID,
        sessionID: event.data.sessionID,
        time: { created: event.created },
      }
      if (item.type !== "user" && item.type !== "synthetic") return store
      return { ...store, inbox: [...store.inbox.filter((entry) => entry.id !== item.id), item] }
    }
    case "session.inbox.cancelled":
      return { ...store, inbox: store.inbox.filter((item) => item.id !== event.data.inboxID) }
    case "session.inbox.delivered": {
      const item = store.inbox.find((entry) => entry.id === event.data.inboxID)
      const inbox = store.inbox.filter((entry) => entry !== item)
      const message = item && inboxMessage(item, event.created)
      return message ? appendMessage({ ...store, inbox }, message) : { ...store, inbox }
    }
    case "session.synthetic":
      return appendMessage(store, {
        id: eventMessageID(event.id),
        type: "synthetic",
        text: event.data.text,
        description: event.data.description,
        metadata: event.data.metadata,
        time: { created: event.created },
      })
    case "session.step.started": {
      const { assistantMessageID: id, agent, model, started } = event.data
      if (store.messages.some((message) => message.id === id))
        return editAssistant(store, id, (assistant) => ({
          ...assistant,
          agent,
          model,
          retry: undefined,
          error: undefined,
          finish: undefined,
          time: { created: started },
        }))
      const settled = editActive(store, (assistant) => ({
        ...assistant,
        retry: undefined,
        time: { ...assistant.time, completed: event.created },
      }))
      return appendMessage(settled, {
        id,
        type: "assistant",
        agent,
        model,
        metadata: event.metadata,
        content: [],
        time: { created: started },
      })
    }
    case "session.step.ended":
      return editAssistant(store, event.data.assistantMessageID, (assistant) => ({
        ...assistant,
        finish: event.data.finish,
        cost: event.data.cost,
        tokens: event.data.tokens,
        time: { ...assistant.time, completed: event.created },
      }))
    case "session.step.failed":
      return editAssistant(store, event.data.assistantMessageID, (assistant) => ({
        ...assistant,
        error: event.data.error,
        finish: event.data.finish ?? "error",
        retry: undefined,
        time: { ...assistant.time, completed: event.created },
      }))
    case "session.retry.scheduled":
      return editAssistant(store, event.data.assistantMessageID, (assistant) => ({
        ...assistant,
        retry: { attempt: event.data.attempt, at: event.data.at, error: event.data.error },
      }))
    case "session.text.started":
      return startContent(store, event.data, textItem, { type: "text", text: "" })
    case "session.text.delta":
      return editContent(store, event.data, textItem, (text) => ({
        ...text,
        text: text.text + event.data.delta,
      }))
    case "session.text.ended":
      return editContent(store, event.data, textItem, (text) => ({
        ...text,
        text: event.data.text,
      }))
    case "session.reasoning.started":
      return startContent(store, event.data, reasoningItem, {
        type: "reasoning",
        text: "",
        time: { created: event.created },
      })
    case "session.reasoning.delta":
      return editContent(store, event.data, reasoningItem, (reasoning) => ({
        ...reasoning,
        text: reasoning.text + event.data.delta,
      }))
    case "session.reasoning.ended":
      return editContent(store, event.data, reasoningItem, (reasoning) => ({
        ...reasoning,
        text: event.data.text,
        time: { created: reasoning.time?.created ?? event.created, completed: event.created },
      }))
    case "session.tool.input.started":
      return startContent(store, event.data, toolItem(event.data.id), {
        type: "tool",
        id: event.data.id,
        name: event.data.name,
        state: { status: "streaming", input: "" },
        time: { created: event.created },
      })
    case "session.tool.called":
      return editContent(store, event.data, toolItem(event.data.id), (tool) => ({
        ...tool,
        state: { status: "running", input: event.data.input, metadata: {} },
        time: { ...tool.time, ran: event.created },
      }))
    case "session.tool.progress":
      return editContent(store, event.data, toolItem(event.data.id), (tool) =>
        tool.state.status === "running"
          ? { ...tool, state: { ...tool.state, metadata: event.data.metadata } }
          : tool
      )
    case "session.tool.success":
      return editContent(store, event.data, toolItem(event.data.id), (tool) =>
        tool.state.status === "running"
          ? {
              ...tool,
              state: {
                status: "completed",
                input: tool.state.input,
                metadata: event.data.metadata,
                content: event.data.content,
              },
              time: { ...tool.time, completed: event.created },
            }
          : tool
      )
    case "session.tool.failed":
      return editContent(store, event.data, toolItem(event.data.id), (tool) =>
        tool.state.status === "streaming" || tool.state.status === "running"
          ? {
              ...tool,
              state: {
                status: "error",
                input: tool.state.status === "running" ? tool.state.input : {},
                error: event.data.error,
                metadata: event.data.metadata,
                content: event.data.content,
              },
              time: { ...tool.time, completed: event.created },
            }
          : tool
      )
    case "session.execution.succeeded":
    case "session.execution.failed":
    case "session.execution.interrupted": {
      const settled = editActive(store, (assistant) => ({ ...assistant, retry: undefined }))
      // A shutdown keeps the execution and the resumed drain continues the turn.
      if (event.type === "session.execution.interrupted" && event.data.reason === "shutdown")
        return settled
      return appendMessage(settled, {
        id: eventMessageID(event.id),
        type: "idle",
        outcome: idleOutcomes[event.type],
        error: event.type === "session.execution.failed" ? event.data.error : undefined,
        time: { created: event.created },
      })
    }
    case "session.compaction.started":
      return appendMessage(
        { ...store, inbox: store.inbox.filter((item) => item.id !== event.data.inputID) },
        {
          id: event.data.inputID ?? eventMessageID(event.id),
          type: "compaction",
          status: "running",
          reason: event.data.reason,
          summary: "",
          time: { created: event.created },
        }
      )
    case "session.compaction.ended":
    case "session.compaction.failed": {
      const index = store.messages.findLastIndex(runningCompaction)
      const current = store.messages[index]
      if (!current) return store
      const { id, time } = current
      const message: SessionMessageInfo =
        event.type === "session.compaction.ended"
          ? {
              id,
              type: "compaction",
              status: "completed",
              reason: event.data.reason,
              summary: event.data.text,
              time,
            }
          : {
              id,
              type: "compaction",
              status: "failed",
              reason: event.data.reason,
              error: event.data.error,
              time,
            }
      return { ...store, messages: store.messages.with(index, message) }
    }
    case "session.revert.committed": {
      const { to } = event.data
      const index = store.messages.findIndex((message) => message.id === to)
      const boundary = index < 0 ? store.messages.findIndex((message) => message.id >= to) : index
      return {
        inbox: store.inbox.filter((item) => item.id < to),
        messages: boundary < 0 ? store.messages : store.messages.slice(0, boundary),
      }
    }
    default:
      return store
  }
}

function applyHitlEvent(store: HitlStore, event: OpenCodeEvent): HitlStore {
  switch (event.type) {
    case "permission.asked":
      return {
        ...store,
        permissions: [...store.permissions.filter((item) => item.id !== event.data.id), event.data],
      }
    case "permission.replied":
      return {
        ...store,
        permissions: store.permissions.filter((item) => item.id !== event.data.requestID),
      }
    case "form.created":
      return {
        ...store,
        forms: [...store.forms.filter((item) => item.id !== event.data.form.id), event.data.form],
      }
    case "form.replied":
    case "form.cancelled":
      return { ...store, forms: store.forms.filter((item) => item.id !== event.data.id) }
    case "session.created":
      return {
        ...store,
        sessions: [
          ...store.sessions.filter((item) => item.id !== event.data.sessionID),
          { id: event.data.sessionID, parentID: event.data.parentID },
        ],
      }
    case "session.deleted":
      return {
        forms: store.forms.filter((item) => item.sessionID !== event.data.sessionID),
        permissions: store.permissions.filter((item) => item.sessionID !== event.data.sessionID),
        sessions: store.sessions.filter((item) => item.id !== event.data.sessionID),
      }
    default:
      return store
  }
}

// A chat includes requests from its sub-agents' sessions.
function firstVisibleRequest<T extends { sessionID: string }>(
  requests: T[],
  sessions: HitlStore["sessions"],
  sessionID?: string
) {
  if (!sessionID || requests.length === 0) return undefined
  const children = Map.groupBy(sessions, (session) => session.parentID)
  const visible = new Set([sessionID])
  for (const id of visible) {
    for (const child of children.get(id) ?? []) visible.add(child.id)
  }
  return requests.find((request) => visible.has(request.sessionID))
}

class SessionUnavailableError extends Error {}

export function sessionInfoQueryOptions(agentName: string, workspaceId: string, sessionID: string) {
  return queryOptions({
    queryFn: async ({ signal, client: queryClient, queryKey }): Promise<SessionInfo | null> => {
      const client = await createAgentOpencodeClient(agentName, workspaceId)
      let info: SessionInfo
      try {
        info = await client.session.get({ sessionID }, { signal })
      } catch (error) {
        signal.throwIfAborted()
        const message = opencodeErrorMessage(error, "Failed to load session")
        if (opencodeUnavailable(error)) {
          await removeSessionState(queryClient, agentName, workspaceId, sessionID)
          throw new SessionUnavailableError(message)
        }
        throw new Error(message)
      }

      // An event may have advanced metadata while this snapshot was in flight.
      const current = queryClient.getQueryData<SessionInfo | null>(queryKey)
      if (current && current.time.updated > info.time.updated) return current
      return info
    },
    queryKey: ["opencode", "sessionInfo", workspaceId, agentName, sessionID] as const,
    // A just-woken Agent can briefly miss a request, but a denial or missing chat is final.
    retry: (count, error) => count < 3 && !(error instanceof SessionUnavailableError),
    staleTime: 60_000,
  })
}

// removeSessionState quarantines an unavailable chat and cancels reads before
// clearing its transcript, drafts and previews. The metadata tombstone also
// rejects delayed stream updates until a fresh authorized read succeeds.
export async function removeSessionState(
  queryClient: QueryClient,
  agentName: string,
  workspaceId: string,
  sessionID: string
) {
  const info = sessionInfoQueryOptions(agentName, workspaceId, sessionID)
  const isRead = sessionReads(workspaceId, agentName, sessionID)
  const matches = (query: Query) => {
    if (isRead(query)) return true
    const key = query.queryKey
    if (key[0] === "chatPreview" || key[0] === "chatQuestionDraft")
      return key[1] === workspaceId && key[2] === agentName && key[3] === sessionID
    return (
      (key[0] === "chatDraft" || key[0] === "chatScroll" || key[0] === "chatPreparedInput") &&
      key[1] === workspaceId &&
      key[2] === agentName &&
      key[4] === sessionID
    )
  }
  await queryClient.cancelQueries({ predicate: matches })
  queryClient.setQueryData(info.queryKey, null)
  await queryClient.invalidateQueries({ queryKey: info.queryKey, exact: true, refetchType: "none" })
  queryClient.removeQueries({
    predicate: (query) => matches(query) && query.queryKey[1] !== "sessionInfo",
  })
  await chatCache.clear([workspaceId, agentName, sessionID])
}

// A removed chat's view stays mounted until navigation lands, so its gateway
// reads observe the tombstone to avoid refetching a deleted session.
export function useSessionRemoved(
  agentName: string,
  workspaceId: string,
  sessionID: string | undefined
) {
  const { data } = useQuery({
    ...sessionInfoQueryOptions(agentName, workspaceId, sessionID ?? ""),
    enabled: false,
    select: (info) => info === null,
  })
  const deletion = useSessionDeletion(workspaceId, agentName, sessionID)
  return data === true || !!deletion
}

export const chatGoneToastId = (workspaceId: string, agentName: string, sessionID: string) =>
  `chat-gone:${workspaceId}:${agentName}:${sessionID}`

// reconcileHistory preserves page boundaries while folding live messages back
// into cached history. Removed turns cannot reappear on return.
function reconcileHistory(
  history: InfiniteData<SessionMessagePage>,
  store: ChatStore
): InfiniteData<SessionMessagePage> {
  const live = new Map(store.messages.map((message) => [message.id, message]))
  const older = new Set(
    history.pages.slice(1).flatMap((page) => page.messages.map((message) => message.id))
  )
  return {
    ...history,
    pages: history.pages.map((page, index) => ({
      ...page,
      inbox: index === 0 ? store.inbox : page.inbox,
      messages:
        index === 0
          ? store.messages.filter((message) => !older.has(message.id))
          : page.messages.flatMap((message) => {
              const current = live.get(message.id)
              return current ? [current] : []
            }),
    })),
  }
}

// Pages arrive newest first, but the transcript reads oldest first.
const historyStore = (pages: SessionMessagePage[]): ChatStore => ({
  inbox: pages[0]?.inbox ?? [],
  messages: pages.toReversed().flatMap((page) => page.messages),
})

// Only server reads replace the live baseline. Publishing settled events
// into the cache must not discard events arriving during that publication.
const storeVersion = (sessionID?: string, history?: InfiniteData<SessionMessagePage>) =>
  `${sessionID}:${history?.pages[0]?.revision}`

// Creation, stream events and revert responses all publish the same metadata.
export async function updateSessionInfo(
  queryClient: QueryClient,
  agentName: string,
  workspaceId: string,
  info: SessionInfo
) {
  const { queryKey } = sessionInfoQueryOptions(agentName, workspaceId, info.id)
  await queryClient.cancelQueries({ queryKey, exact: true })
  queryClient.setQueryData(queryKey, (current) => {
    if (current === null || (current && current.time.updated > info.time.updated)) return current
    return info
  })
}

// The latest turn's file changes, compared from its first to last snapshot.
export function sessionDiffQueryOptions(agentName: string, workspaceId: string, sessionID: string) {
  return queryOptions({
    queryKey: ["opencode", "sessionDiff", workspaceId, agentName, sessionID] as const,
    queryFn: async ({ signal, client: queryClient }) => {
      if (sessionDeletion(queryClient, workspaceId, agentName, sessionID)) return null
      const client = await createAgentOpencodeClient(agentName, workspaceId)
      try {
        const diffs = await client.session.diff({ sessionID, context: 0 }, { signal })
        if (diffs.length === 0) return null
        return diffs.reduce(
          (total, diff) => ({
            additions: total.additions + diff.additions,
            deletions: total.deletions + diff.deletions,
          }),
          { additions: 0, deletions: 0 }
        )
      } catch (error) {
        throw new Error(opencodeErrorMessage(error, "Failed to load session changes"))
      }
    },
    retry: false,
    staleTime: 60_000,
  })
}

export function sessionMessagesQueryOptions(
  agentName: string,
  workspaceId: string,
  sessionID: string
) {
  return infiniteQueryOptions({
    initialPageParam: { limit: 20 } satisfies SessionMessagePageParam,
    queryFn: async ({
      pageParam,
      signal,
    }: {
      pageParam: SessionMessagePageParam
      signal: AbortSignal
    }): Promise<SessionMessagePage> => {
      const client = await createAgentOpencodeClient(agentName, workspaceId)

      async function loadMessages() {
        const messages: SessionMessageInfo[] = []
        let { cursor, limit } = pageParam
        // OpenCode pages individual messages, while the timeline renders turns
        // rooted at prompts. Follow cursors when a page starts inside a turn.
        for (;;) {
          const page = await client.message.list(
            cursor ? { sessionID, cursor, limit } : { sessionID, limit, order: "desc" },
            { signal }
          )
          messages.unshift(...page.data.toReversed())
          // OpenCode returns a cursor even from the last page.
          cursor = page.data.length < limit ? undefined : (page.cursor.next ?? undefined)
          const first = messages[0]
          if (!cursor || first?.type === "user" || first?.type === "synthetic")
            return { cursor, messages }
          limit = historyMessagePageSize
        }
      }

      try {
        const [inbox, { cursor, messages }] = await Promise.all([
          pageParam.cursor ? [] : client.session.inbox.list({ sessionID }, { signal }),
          loadMessages(),
        ])
        return { cursor, inbox, messages, revision: ++historyRevision }
      } catch (error) {
        throw new Error(opencodeErrorMessage(error, "Failed to load session messages"))
      }
    },
    getNextPageParam: (page): SessionMessagePageParam | undefined =>
      page.cursor ? { cursor: page.cursor, limit: historyMessagePageSize } : undefined,
    queryKey: ["opencode", "sessionMessages", workspaceId, agentName, sessionID] as const,
    // The event stream owns reconciliation, including browser reconnects.
    refetchOnMount: (query) => query.state.isInvalidated,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    retry: false,
    staleTime: 5_000,
  })
}

// Requests are listed per location, so Coding checkouts read their own.
function sessionTreeQueryOptions(
  agentName: string,
  workspaceId: string,
  sessionID: string,
  directory: string
) {
  return queryOptions({
    queryFn: async ({ signal }): Promise<HitlStore> => {
      const client = await createAgentOpencodeClient(agentName, workspaceId, directory)
      try {
        const [sessions, forms, permissions] = await Promise.all([
          client.session.list({ parentID: sessionID, limit: 100 }, { signal }),
          client.form.list({}, { signal }),
          client.permission.request.list({}, { signal }),
        ])
        return { forms: forms.data, permissions: permissions.data, sessions: sessions.data }
      } catch (error) {
        throw new Error(opencodeErrorMessage(error, "Failed to load pending requests"))
      }
    },
    queryKey: ["opencode", "chatHitl", workspaceId, agentName, sessionID, directory],
    retry: false,
    staleTime: 5_000,
  })
}

function sessionStatusQueryOptions(agentName: string, workspaceId: string) {
  return queryOptions({
    queryFn: async (): Promise<SessionActiveOutput> => {
      const client = await createAgentOpencodeClient(agentName, workspaceId)
      try {
        return await client.session.active()
      } catch (error) {
        throw new Error(opencodeErrorMessage(error, "Failed to load session status"))
      }
    },
    queryKey: ["opencode", "sessionStatus", workspaceId, agentName] as const,
    retry: false,
  })
}

const hitlEvents = new Set([
  "permission.asked",
  "permission.replied",
  "form.created",
  "form.replied",
  "form.cancelled",
  "session.created",
  "session.deleted",
])
const sessionMetadataEvents = new Set([
  "session.renamed",
  "session.agent.selected",
  "session.model.selected",
  "session.metadata.updated",
  "session.archived",
  "session.unarchived",
  "session.revert.staged",
  "session.revert.cleared",
  "session.revert.committed",
])

/**
 * useOpencodeChat reads a conversation from its Agent. While the Agent isn't
 * live it makes no Agent calls, and the gateway's fresh access check gates any
 * transcript, including the local preview.
 */
export function useOpencodeChat(
  agentName: string,
  workspaceId: string,
  sessionID: string | undefined,
  userID: string | undefined,
  { live: agentLive, accessConfirmed }: { live: boolean; accessConfirmed: boolean }
) {
  const deletion = useSessionDeletion(workspaceId, agentName, sessionID)
  const live = agentLive && !deletion
  const queryClient = useQueryClient()
  const [liveStore, setLiveStore] = useState<{ store: ChatStore; version: string }>()
  // Several event batches can arrive before React renders. Each builds on the last.
  const latestLive = useRef(liveStore)
  const [streamError, setStreamError] = useState<string>()
  const [streamEpoch, setStreamEpoch] = useState(0)
  const sessionOptions = sessionInfoQueryOptions(agentName, workspaceId, sessionID ?? "")
  const [openingSession] = useState(() => queryClient.getQueryState(sessionOptions.queryKey))
  const session = useQuery({ ...sessionOptions, enabled: Boolean(sessionID) && live })
  const authorized = session.data !== null && session.data !== undefined
  const liveSession = live && Boolean(sessionID && authorized)
  const previewKey = JSON.stringify([userID, workspaceId, agentName, sessionID])
  const historyOptions = sessionMessagesQueryOptions(agentName, workspaceId, sessionID ?? "")
  const [openingHistory] = useState(() => queryClient.getQueryState(historyOptions.queryKey))
  const history = useInfiniteQuery({ ...historyOptions, enabled: liveSession })
  const preview = useQuery(
    queryOptions({
      queryKey: ["chatPreview", workspaceId, agentName, sessionID, previewKey],
      queryFn: async () => (await chatCache.read(previewKey)) ?? null,
      enabled: Boolean(userID && sessionID && !history.data),
      staleTime: Infinity,
      gcTime: 0,
    })
  )
  const { fetchNextPage: fetchNextHistoryPage } = history
  const directory = session.data?.location.directory
  const hitlOptions = sessionTreeQueryOptions(
    agentName,
    workspaceId,
    sessionID ?? "",
    directory ?? ""
  )
  const hitl = useQuery({ ...hitlOptions, enabled: liveSession })
  const refetchSession = session.refetch
  const refetchHistory = history.refetch
  const refetchHitl = hitl.refetch
  const statusOptions = sessionStatusQueryOptions(agentName, workspaceId)
  const status = useQuery({ ...statusOptions, enabled: liveSession })
  const refetchStatus = status.refetch
  const sessionUnavailable = session.data === null
  const sessionReady =
    !openingSession?.isInvalidated || session.dataUpdatedAt !== openingSession.dataUpdatedAt
  const historyReady =
    !openingHistory?.isInvalidated || history.dataUpdatedAt !== openingHistory.dataUpdatedAt
  // The preview bridges until the Agent confirms the conversation itself.
  const previewing =
    accessConfirmed &&
    !sessionUnavailable &&
    (!live || (session.data === undefined && !session.error))
  const previewMessages =
    !history.data && ((authorized && !openingSession?.isInvalidated) || previewing)
      ? preview.data
      : undefined
  const readable =
    Boolean(sessionID) && (previewing || (authorized && sessionReady && historyReady))
  const baseStore = useMemo((): ChatStore => {
    if (!readable) return emptyChatStore
    if (history.data) return historyStore(history.data.pages)
    return { inbox: [], messages: previewMessages ?? [] }
  }, [history.data, previewMessages, readable])
  const firstHistoryPage = history.data?.pages[0]
  const baseStoreVersion = storeVersion(sessionID, history.data)
  const store = readable && liveStore?.version === baseStoreVersion ? liveStore.store : baseStore

  const hitlStore = hitl.data ?? emptyHitlStore
  // A form with only links sends people in other clients to this page.
  const questions = hitlStore.forms.filter(({ fields }) =>
    fields.some((field) => field.type !== "external")
  )

  useEffect(() => {
    if (!liveSession) return
    const pending = new Map<string, "Approval" | "Input">()
    for (const form of questions) pending.set(form.sessionID, "Input")
    for (const request of hitlStore.permissions) pending.set(request.sessionID, "Approval")
    for (const [id, activity] of pending) {
      if (id !== sessionID)
        queryClient.setQueryData(
          sessionActivityOptions(workspaceId, agentName, id).queryKey,
          activity
        )
    }
  }, [agentName, hitlStore, liveSession, queryClient, questions, sessionID, workspaceId])

  const flushEvents = useEffectEvent((events: OpenCodeEvent[]) => {
    if (!sessionID || sessionDeletion(queryClient, workspaceId, agentName, sessionID)) return false

    const storeEvents: OpenCodeEvent[] = []
    let refreshSession = false
    let refreshBrowser = false
    let refreshHistory = false
    const changedDiffs = new Set<string>()
    const nextHitlEvents: OpenCodeEvent[] = []
    const inactive = new Map<string, OpenCodeEvent[]>()

    for (const event of events) {
      if (hitlEvents.has(event.type)) nextHitlEvents.push(event)
      if (event.type === "server.connected" || !("sessionID" in event.data)) continue
      const target = event.data.sessionID
      if (event.type === "session.execution.started")
        queryClient.setQueryData(
          statusOptions.queryKey,
          (current) => current && { ...current, [target]: { type: "running" } }
        )
      if (Object.hasOwn(idleOutcomes, event.type)) {
        queryClient.setQueryData(statusOptions.queryKey, (current) => {
          if (!current) return current
          const { [target]: _, ...rest } = current
          return rest
        })
        changedDiffs.add(target)
      }
      if (sessionMetadataEvents.has(event.type)) {
        if (target === sessionID) refreshSession = true
        changedDiffs.add(target)
      }
      if (target === sessionID && event.type === "session.tool.success") {
        // Only a page the viewer has not seen yet needs a read. The live view reports the rest.
        const tabId = event.data.metadata?.tabId
        const browser = queryClient.getQueryData(
          browserQueryOptions(workspaceId, agentName, sessionID).queryKey
        )
        if (typeof tabId === "string" && !browser?.tabs.some((tab) => tab.id === tabId))
          refreshBrowser = true
      }
      if (event.type === "session.deleted") {
        void removeSessionState(queryClient, agentName, workspaceId, target)
        void chatCache.clear([workspaceId, agentName, target])
      }
      if (target === sessionID) storeEvents.push(event)
      else {
        const activity = backgroundActivity(event)
        if (activity !== undefined)
          queryClient.setQueryData(
            sessionActivityOptions(workspaceId, agentName, target).queryKey,
            activity
          )
        const batch = inactive.get(target)
        if (batch) batch.push(event)
        else inactive.set(target, [event])
      }
    }

    if (refreshBrowser)
      void queryClient.invalidateQueries({
        queryKey: browserQueryOptions(workspaceId, agentName, sessionID).queryKey,
        exact: true,
      })

    for (const [id, events] of inactive) {
      const { queryKey } = sessionMessagesQueryOptions(agentName, workspaceId, id)
      if (!queryClient.getQueryData(queryKey)) continue
      void queryClient.cancelQueries({ queryKey }).then(() => {
        queryClient.setQueryData<InfiniteData<SessionMessagePage>>(
          queryKey,
          (history) =>
            history &&
            reconcileHistory(history, events.reduce(applyEvent, historyStore(history.pages)))
        )
      })
    }

    for (const id of changedDiffs) {
      const { queryKey } = sessionDiffQueryOptions(agentName, workspaceId, id)
      // Cancel initial reads too, so an older response cannot replace a diff
      // published while that read was in flight.
      void queryClient
        .cancelQueries({ queryKey })
        .then(() => queryClient.invalidateQueries({ queryKey }))
    }

    if (storeEvents.length > 0) {
      // React renders a finished read later. Events added to the older version would be lost.
      const read = queryClient.getQueryData(historyOptions.queryKey)
      const version = storeVersion(sessionID, read)
      let next = baseStore
      if (latestLive.current?.version === version) next = latestLive.current.store
      else if (read) next = historyStore(read.pages)
      for (const event of storeEvents) {
        // Admitted before this view loaded its inbox, so only history has the prompt.
        if (
          event.type === "session.inbox.delivered" &&
          !next.inbox.some((item) => item.id === event.data.inboxID) &&
          !next.messages.some((message) => message.id === event.data.inboxID)
        )
          refreshHistory = true
        // Without its start here, only history knows which compaction this settles.
        if (
          (event.type === "session.compaction.ended" ||
            event.type === "session.compaction.failed") &&
          !next.messages.some(runningCompaction)
        )
          refreshHistory = true
        next = applyEvent(next, event)
      }
      latestLive.current = { store: next, version }
      setLiveStore(latestLive.current)
      // Tools still running when execution ends were settled by a projection
      // this view did not observe.
      if (
        storeEvents.some((event) => Object.hasOwn(idleOutcomes, event.type)) &&
        next.messages.some(
          (message) =>
            message.type === "assistant" &&
            message.content.some(
              (item) =>
                item.type === "tool" &&
                (item.state.status === "streaming" || item.state.status === "running")
            )
        )
      )
        refreshHistory = true
    }

    if (nextHitlEvents.length > 0) {
      // A pending snapshot must not resurrect a question already answered
      // while navigating back. Keep events in the same cache as snapshots.
      void queryClient.cancelQueries({ queryKey: hitlOptions.queryKey, exact: true }).then(() => {
        queryClient.setQueryData(hitlOptions.queryKey, (current) =>
          current ? nextHitlEvents.reduce(applyHitlEvent, current) : current
        )
      })
    }

    // Events supply final content and removals. Refetching a moving history
    // page on completion replaces mounted turns and their geometry.
    if (refreshSession) void refetchSession()
    return refreshHistory
  })

  useEffect(() => {
    if (!sessionID || !directory || !live) return

    const deleting = () => sessionDeletion(queryClient, workspaceId, agentName, sessionID)
    const sessionKey = sessionInfoQueryOptions(agentName, workspaceId, sessionID).queryKey.slice(
      0,
      -1
    )
    const historyKey = sessionMessagesQueryOptions(agentName, workspaceId, sessionID).queryKey
    const diffKey = sessionDiffQueryOptions(agentName, workspaceId, sessionID).queryKey
    const abortController = new AbortController()
    const queue: OpenCodeEvent[] = []
    let flushTimer: ReturnType<typeof setTimeout> | undefined
    let textLength = 0
    let reading: Promise<unknown> | undefined

    function flushQueue() {
      clearTimeout(flushTimer)
      flushTimer = undefined
      if (!reading && queue.length > 0 && flushEvents(queue.splice(0))) void readHistory()
    }

    // This chat's later events stay queued, because the read replaces what they would edit.
    async function readHistory() {
      const read = refetchHistory()
      reading = read
      await read
      if (reading !== read) return
      reading = undefined
      flushQueue()
    }

    function lost(down: boolean) {
      if (!down || deleting()) return
      flushQueue()
      void queryClient.invalidateQueries({ queryKey: sessionKey, refetchType: "none" })
      void refetchSession()
      setStreamError("Connection lost. Reconnecting...")
    }

    async function consume() {
      const { signal } = abortController
      const events = follow(
        signal,
        async (connection) =>
          (await createAgentOpencodeClient(agentName, workspaceId, directory)).event.subscribe({
            signal: connection,
          }),
        lost
      )
      for await (const event of events) {
        if (signal.aborted) return
        if (event.type === "server.connected") {
          if (deleting()) continue
          reading = undefined
          flushQueue()
          void queryClient.invalidateQueries({ queryKey: diffKey })
          const opening = !queryClient.getQueryData(historyKey)
          await Promise.all([refetchSession(), refetchHistory(), refetchHitl(), refetchStatus()])
          // That joined a first read from before this stream, which can miss events.
          if (opening) void readHistory()
          setStreamError(undefined)
          continue
        }

        // Approvals and other chats do not wait for this chat's history.
        const transcript =
          "sessionID" in event.data &&
          event.data.sessionID === sessionID &&
          !hitlEvents.has(event.type)
        if (reading && !transcript) {
          flushEvents([event])
          continue
        }

        // Show the opening words quickly. Batch sustained output so large
        // Markdown blocks need fewer parses. Lifecycle events still flush immediately.
        if (event.type === "session.text.started" && event.data.sessionID === sessionID)
          textLength = 0
        if (event.type === "session.text.delta" || event.type === "session.reasoning.delta") {
          const activeText =
            event.type === "session.text.delta" && event.data.sessionID === sessionID
          const delay = activeText && textLength > 512 ? 240 : 32
          if (activeText) textLength += event.data.delta.length
          const previous = queue.at(-1)
          const merges =
            previous?.type === event.type &&
            previous.data.sessionID === event.data.sessionID &&
            previous.data.assistantMessageID === event.data.assistantMessageID
          if (merges) {
            queue[queue.length - 1] = {
              ...event,
              data: { ...event.data, delta: previous.data.delta + event.data.delta },
            }
          } else queue.push(event)
          if (queue.length >= 512) flushQueue()
          else flushTimer ??= setTimeout(flushQueue, delay)
          continue
        }
        queue.push(event)
        flushQueue()
      }
    }

    void consume()

    return () => {
      abortController.abort()
      clearTimeout(flushTimer)
      reading = undefined
    }
  }, [
    agentName,
    directory,
    queryClient,
    refetchHistory,
    refetchHitl,
    refetchSession,
    refetchStatus,
    live,
    sessionID,
    streamEpoch,
    workspaceId,
  ])

  const { messages, inbox } = live || accessConfirmed ? store : emptyChatStore
  const permissionRequest = firstVisibleRequest(
    hitlStore.permissions,
    hitlStore.sessions,
    sessionID
  )
  const formRequest =
    permissionRequest === undefined
      ? firstVisibleRequest(questions, hitlStore.sessions, sessionID)
      : undefined
  const isBusy = deriveSessionIsBusy(
    messages,
    sessionID && status.data ? sessionID in status.data : undefined
  )
  const activeMessage = isBusy
    ? messages.findLast(
        (message): message is SessionMessageAssistant =>
          message.type === "assistant" && !message.time.completed
      )
    : undefined
  const activeSubagents =
    sessionID && !isBusy
      ? hitlStore.sessions.filter(({ parentID, id }) => parentID === sessionID && status.data?.[id])
          .length
      : 0
  const publishHistory = useEffectEvent(async (leaving: boolean) => {
    if (
      !sessionID ||
      !firstHistoryPage ||
      sessionUnavailable ||
      !liveStore ||
      liveStore.version !== baseStoreVersion
    )
      return
    if (history.isFetching && !leaving) return
    if (leaving) await queryClient.cancelQueries({ queryKey: historyOptions.queryKey, exact: true })
    const info = sessionInfoQueryOptions(agentName, workspaceId, sessionID)
    // Logout and deletion clear metadata before unmounting this view.
    if (!queryClient.getQueryData(info.queryKey)) return
    queryClient.setQueryData<InfiniteData<SessionMessagePage>>(
      historyOptions.queryKey,
      (current) => current && reconcileHistory(current, liveStore.store)
    )
  })
  useEffect(() => {
    if (!isBusy) void publishHistory(false)
  }, [isBusy, liveStore, baseStoreVersion, history.isFetching])
  useEffect(
    () => () => {
      void publishHistory(true)
    },
    [sessionID]
  )
  useEffect(() => {
    if (!userID || !sessionID || !authorized || !history.data || session.error || isBusy) return
    // Persist settled live text without refetching or serializing each chunk.
    return chatCache.schedule(previewKey, [workspaceId, agentName, sessionID], messages)
  }, [
    userID,
    sessionID,
    authorized,
    history.data,
    session.error,
    isBusy,
    messages,
    previewKey,
    workspaceId,
    agentName,
  ])
  // Undelivered prompts render after the transcript until OpenCode admits them.
  const timelineMessages = useMemo(
    () => [...messages, ...inbox.flatMap((item) => inboxMessage(item, item.time.created) ?? [])],
    [messages, inbox]
  )
  const pending = useMemo(() => inbox.map((item) => item.id), [inbox])

  const reload = useCallback(() => {
    if (!sessionID) return
    void refetchSession()
    if (!authorized) return
    void refetchHistory()
    void refetchHitl()
    void refetchStatus()
    // Only the stream's own read is ordered with its events.
    setStreamEpoch((current) => current + 1)
  }, [authorized, refetchHistory, refetchHitl, refetchSession, refetchStatus, sessionID])

  const reconnectStream = useCallback(() => {
    setStreamError(undefined)
    setStreamEpoch((current) => current + 1)
  }, [])
  const loadEarlier = useCallback(async () => {
    if (!sessionID) return

    const result = await fetchNextHistoryPage({ cancelRefetch: false })
    const page = result.data?.pages.at(-1)
    if (!page) return

    // Without live events the timeline renders the cached pages, including this one.
    const current = latestLive.current
    if (current?.version !== storeVersion(sessionID, result.data)) return
    const { messages } = current.store
    const known = new Set(messages.map((message) => message.id))
    const earlier = page.messages.filter((message) => !known.has(message.id))
    latestLive.current = {
      ...current,
      store: { ...current.store, messages: [...earlier, ...messages] },
    }
    setLiveStore(latestLive.current)
  }, [fetchNextHistoryPage, sessionID])

  return {
    blocked: permissionRequest !== undefined || formRequest !== undefined,
    loadError:
      session.error?.message ??
      history.error?.message ??
      hitl.error?.message ??
      status.error?.message,
    isBusy,
    hasEarlierMessages: live && history.hasNextPage,
    isLoadingEarlier: history.isFetchingNextPage,
    isRefreshingHistory: history.isFetching && !history.isFetchingNextPage,
    isPending:
      Boolean(sessionID) &&
      !sessionUnavailable &&
      (session.isPending || history.isPending || !sessionReady || !historyReady),
    loadEarlier,
    loaded: Boolean(history.data),
    transcriptShown:
      (previewing && Boolean(previewMessages?.length)) ||
      (Boolean(history.data) && (live || accessConfirmed)),
    messages: timelineMessages,
    pending,
    permissionRequest,
    formRequest,
    previewPending: Boolean(userID && sessionID && !history.data) && preview.isPending,
    reconnectStream,
    reload,
    retry: activeMessage?.retry,
    activeSubagents,
    waitingForSteps: activeMessage?.content.some(
      (part) =>
        part.type === "tool" && part.name === "wait_steps" && part.state.status === "running"
    ),
    session: session.data ?? undefined,
    sessionUnavailable,
    streamError,
  }
}
