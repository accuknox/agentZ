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

const markdownFence = /^( *)(`{3,}|~{3,})/
const markdownListItem = /^[ \t]*(?:[-*+]|\d{1,9}[.)])[ \t]/
const markdownSection = /^ {0,3}(?:#{1,6}(?:[ \t]|$)|\*\*(?:[^*]|\*(?!\*))+\*\*:?$)/
const markdownHeading = /^#{1,6}(?:[ \t]|$)/

// Keep unfinished paragraphs, section headings and fences out of the rendered
// prefix. The authoritative stream retains every character for completion.
function readyAssistantText(text: string): string {
  let fence = ""
  let fenceIndent = 0
  let boundary = 0
  let start = 0
  let title = false
  for (;;) {
    const newline = text.indexOf("\n", start)
    const line = text.slice(start, newline < 0 ? text.length : newline).replace(/[ \t\r]+$/, "")
    if (!fence && start > 0 && !title && markdownListItem.test(line)) boundary = start
    if (newline < 0) break
    const match = markdownFence.exec(line)
    if (match) {
      const marker = match[0].trimStart()
      const indent = match[0].length - marker.length
      if (!fence) {
        fence = marker
        fenceIndent = indent
        title = false
      } else if (
        marker[0] === fence[0] &&
        marker.length >= fence.length &&
        indent <= fenceIndent + 3 &&
        line.length === indent + marker.length
      ) {
        fence = ""
        boundary = newline + 1
      }
    } else if (!fence && /^[ \t]*$/.test(line) && start > 0) {
      if (!title) boundary = newline + 1
    } else if (!fence) {
      if (start > 0 && !title && markdownHeading.test(line)) boundary = start
      title = markdownSection.test(line)
    }
    start = newline + 1
  }
  return text.slice(0, boundary)
}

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

// Streaming events target the latest content item of a kind.
function editContent<T extends Content>(
  store: ChatStore,
  messageID: string,
  match: (item: Content) => item is T,
  edit: (item: T) => T
): ChatStore {
  return editAssistant(store, messageID, (assistant) => {
    const item = assistant.content.findLast(match)
    if (!item) return assistant
    const index = assistant.content.lastIndexOf(item)
    return { ...assistant, content: assistant.content.with(index, edit(item)) }
  })
}

type Content = SessionMessageAssistant["content"][number]
const textItem = (item: Content): item is SessionMessageAssistantText => item.type === "text"
const reasoningItem = (item: Content): item is SessionMessageAssistantReasoning =>
  item.type === "reasoning" && !item.time?.completed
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

const idleOutcomes = {
  "session.execution.succeeded": "succeeded",
  "session.execution.failed": "failed",
  "session.execution.interrupted": "interrupted",
} as const

// applyEvent mirrors OpenCode's message projector for one session, so live
// events and history reads converge on the same transcript.
function applyEvent(store: ChatStore, event: OpenCodeEvent): ChatStore {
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
      return editAssistant(store, event.data.assistantMessageID, (assistant) => ({
        ...assistant,
        content: [...assistant.content, { type: "text", text: "" }],
      }))
    case "session.text.delta":
      return editContent(store, event.data.assistantMessageID, textItem, (text) => ({
        ...text,
        text: text.text + event.data.delta,
      }))
    case "session.text.ended":
      return editContent(store, event.data.assistantMessageID, textItem, (text) => ({
        ...text,
        text: event.data.text,
      }))
    case "session.reasoning.started":
      return editAssistant(store, event.data.assistantMessageID, (assistant) => ({
        ...assistant,
        content: [
          ...assistant.content,
          { type: "reasoning", text: "", time: { created: event.created } },
        ],
      }))
    case "session.reasoning.delta":
      return editContent(store, event.data.assistantMessageID, reasoningItem, (reasoning) => ({
        ...reasoning,
        text: reasoning.text + event.data.delta,
      }))
    case "session.reasoning.ended":
      return editContent(store, event.data.assistantMessageID, reasoningItem, (reasoning) => ({
        ...reasoning,
        text: event.data.text,
        time: { created: reasoning.time?.created ?? event.created, completed: event.created },
      }))
    case "session.tool.input.started":
      return editAssistant(store, event.data.assistantMessageID, (assistant) => ({
        ...assistant,
        content: [
          ...assistant.content,
          {
            type: "tool",
            id: event.data.id,
            name: event.data.name,
            state: { status: "streaming", input: "" },
            time: { created: event.created },
          },
        ],
      }))
    case "session.tool.called":
      return editContent(store, event.data.assistantMessageID, toolItem(event.data.id), (tool) => ({
        ...tool,
        state: { status: "running", input: event.data.input, metadata: {} },
        time: { ...tool.time, ran: event.created },
      }))
    case "session.tool.progress":
      return editContent(store, event.data.assistantMessageID, toolItem(event.data.id), (tool) =>
        tool.state.status === "running"
          ? { ...tool, state: { ...tool.state, metadata: event.data.metadata } }
          : tool
      )
    case "session.tool.success":
      return editContent(store, event.data.assistantMessageID, toolItem(event.data.id), (tool) =>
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
      return editContent(store, event.data.assistantMessageID, toolItem(event.data.id), (tool) =>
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
      const index = store.messages.findLastIndex(
        (message) => message.type === "compaction" && message.status === "running"
      )
      const current = store.messages[index]
      const id = current?.id ?? eventMessageID(event.id)
      const time = current?.time ?? { created: event.created }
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
      return current
        ? { ...store, messages: store.messages.with(index, message) }
        : appendMessage(store, message)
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
    // A just-woken Agent can briefly miss a request; a denial or missing chat is final.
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
  const [liveStore, setLiveStore] = useState<{ store: ChatStore; version: object }>()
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
  const previewing = accessConfirmed && session.data === undefined && !session.error
  const previewMessages =
    !history.data && ((authorized && !openingSession?.isInvalidated) || previewing)
      ? preview.data
      : undefined
  const baseStore = useMemo((): ChatStore => {
    if (!sessionID || !(previewing || (authorized && sessionReady && historyReady)))
      return { inbox: [], messages: [] }
    if (history.data) return historyStore(history.data.pages)
    return { inbox: [], messages: previewMessages ?? [] }
  }, [authorized, history.data, historyReady, previewing, sessionID, sessionReady, previewMessages])
  // Only server reads replace the live baseline. Publishing settled events
  // into the cache must not discard events arriving during that publication.
  const firstHistoryPage = history.data?.pages[0]
  const historyVersion = firstHistoryPage?.revision
  const baseStoreVersion = useMemo(
    () => ({ historyVersion, sessionID }),
    [historyVersion, sessionID]
  )
  const store =
    !sessionUnavailable && liveStore?.version === baseStoreVersion ? liveStore.store : baseStore

  const hitlStore = hitl.data ?? emptyHitlStore

  useEffect(() => {
    if (!liveSession) return
    const pending = new Map<string, "Approval" | "Input">()
    for (const form of hitlStore.forms) pending.set(form.sessionID, "Input")
    for (const request of hitlStore.permissions) pending.set(request.sessionID, "Approval")
    for (const [id, activity] of pending) {
      if (id !== sessionID)
        queryClient.setQueryData(
          sessionActivityOptions(workspaceId, agentName, id).queryKey,
          activity
        )
    }
  }, [agentName, hitlStore, liveSession, queryClient, sessionID, workspaceId])

  const flushEvents = useEffectEvent((events: OpenCodeEvent[]) => {
    if (!sessionID || sessionDeletion(queryClient, workspaceId, agentName, sessionID)) return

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
      if (
        target === sessionID &&
        event.type === "session.tool.success" &&
        store.messages.some(
          (message) =>
            message.type === "assistant" &&
            message.content.some(
              (item) =>
                item.type === "tool" &&
                item.id === event.data.id &&
                (item.name === "preview_open" || item.name === "preview_close")
            )
        )
      )
        // The tool result arrives before the next status poll and can reveal
        // the tab immediately. Polling still discovers popups and missed events.
        refreshBrowser = true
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
      let next =
        latestLive.current?.version === baseStoreVersion ? latestLive.current.store : baseStore
      for (const event of storeEvents) {
        // Admitted before this view loaded its inbox, so only history has the prompt.
        if (
          event.type === "session.inbox.delivered" &&
          !next.inbox.some((item) => item.id === event.data.inboxID) &&
          !next.messages.some((message) => message.id === event.data.inboxID)
        )
          refreshHistory = true
        next = applyEvent(next, event)
      }
      latestLive.current = { store: next, version: baseStoreVersion }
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
    if (refreshHistory) void refetchHistory()
  })

  useEffect(() => {
    if (!sessionID || !directory || !live) return

    const deleting = () => sessionDeletion(queryClient, workspaceId, agentName, sessionID)
    const sessionKey = sessionInfoQueryOptions(agentName, workspaceId, sessionID).queryKey.slice(
      0,
      -1
    )
    const diffKey = sessionDiffQueryOptions(agentName, workspaceId, sessionID).queryKey
    const abortController = new AbortController()
    const queue: OpenCodeEvent[] = []
    let flushTimer: ReturnType<typeof setTimeout> | undefined

    function flushQueue() {
      clearTimeout(flushTimer)
      flushTimer = undefined
      if (queue.length === 0) return
      flushEvents(queue.splice(0))
    }

    function lost(down: boolean) {
      if (!down || deleting()) return
      flushQueue()
      void queryClient.invalidateQueries({ queryKey: sessionKey, refetchType: "none" })
      void refetchSession()
      setStreamError("Connection lost. Reconnecting…")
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
          flushQueue()
          void queryClient.invalidateQueries({ queryKey: diffKey })
          await Promise.all([refetchSession(), refetchHistory(), refetchHitl(), refetchStatus()])
          setStreamError(undefined)
          continue
        }

        // Bound raw delta processing. Visible paragraphs are gated below.
        // Lifecycle events flush preceding text immediately, so approvals
        // and final output never wait. Only adjacent deltas can safely merge.
        if (event.type === "session.text.delta") {
          const previous = queue.at(-1)
          const merges =
            previous?.type === "session.text.delta" &&
            previous.data.sessionID === event.data.sessionID &&
            previous.data.assistantMessageID === event.data.assistantMessageID
          if (merges) {
            queue[queue.length - 1] = {
              ...event,
              data: { ...event.data, delta: previous.data.delta + event.data.delta },
            }
          } else queue.push(event)
          if (queue.length >= 512) flushQueue()
          else flushTimer ??= setTimeout(flushQueue, 50)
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

  const messages = store.messages
  const permissionRequest = firstVisibleRequest(
    hitlStore.permissions,
    hitlStore.sessions,
    sessionID
  )
  const formRequest =
    permissionRequest === undefined
      ? firstVisibleRequest(hitlStore.forms, hitlStore.sessions, sessionID)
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
  const bufferText = isBusy && !permissionRequest && !formRequest && !activeMessage?.retry
  // Text is final once a later item starts or the provider response ends.
  const streamingText = useMemo(
    () =>
      bufferText
        ? messages.flatMap((message) => {
            if (message.type !== "assistant" || message.time.streamed || message.time.completed)
              return []
            const last = message.content.at(-1)
            return last?.type === "text"
              ? [{ key: `${message.id}:${message.content.length - 1}`, text: last.text }]
              : []
          })
        : [],
    [bufferText, messages]
  )
  const [publishedText, setPublishedText] = useState<Record<string, { text: string; at: number }>>(
    {}
  )
  const publishParagraphs = useEffectEvent(() => {
    const now = performance.now()
    const next: typeof publishedText = {}
    let changed = false
    for (const part of streamingText) {
      const previous = publishedText[part.key]
      if (previous) next[part.key] = previous
      if (previous && now - previous.at < 400) continue
      const text = readyAssistantText(part.text)
      if (!text || text === previous?.text) continue
      next[part.key] = { text, at: now }
      changed = true
    }
    if (changed) setPublishedText(next)
  })
  useEffect(() => {
    if (streamingText.length === 0) return
    const now = performance.now()
    const delay = Math.min(
      ...streamingText.map((part) =>
        Math.max(0, 400 - (now - (publishedText[part.key]?.at ?? -400)))
      )
    )
    const timer = setTimeout(publishParagraphs, delay)
    return () => clearTimeout(timer)
  }, [streamingText, publishedText])
  const textByPart = useMemo(() => {
    const text: Record<string, string> = {}
    for (const part of streamingText) {
      const prefix = publishedText[part.key]?.text ?? ""
      text[part.key] = part.text.startsWith(prefix) ? prefix : ""
    }
    return text
  }, [streamingText, publishedText])
  // Undelivered prompts render after the transcript until OpenCode admits them.
  const timelineMessages = useMemo(
    () => [
      ...messages,
      ...store.inbox.flatMap((item) => inboxMessage(item, item.time.created) ?? []),
    ],
    [messages, store.inbox]
  )
  const pending = useMemo(() => store.inbox.map((item) => item.id), [store.inbox])

  const reload = useCallback(() => {
    if (!sessionID) return
    void refetchSession()
    if (!authorized) return
    void refetchHistory()
    void refetchHitl()
    void refetchStatus()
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

    const current = latestLive.current
    const base = current?.version === baseStoreVersion ? current.store : baseStore
    const known = new Set(base.messages.map((message) => message.id))
    latestLive.current = {
      store: {
        ...base,
        messages: [...page.messages.filter((message) => !known.has(message.id)), ...base.messages],
      },
      version: baseStoreVersion,
    }
    setLiveStore(latestLive.current)
  }, [baseStore, baseStoreVersion, fetchNextHistoryPage, sessionID])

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
    textByPart,
  }
}
