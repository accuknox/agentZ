import {
  infiniteQueryOptions,
  hashKey,
  type InfiniteData,
  type QueryClient,
} from "@tanstack/react-query"
import { nanoid } from "nanoid"
import { createContext } from "react"
import type { ListAgentActionResponse, WorkspacePath } from "@/data/types"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import {
  type ChatSessionShelf,
  listChatSessions,
  type ChatSession,
  type ChatSessionGroup,
  type ChatSessionPreference,
  type Workspace,
  type ListChatSessionsResponse,
} from "@/lib/gateway/client"

export type NavSessionsProps = {
  userId: string
  workspaceType: Workspace["type"]
  agents: ListAgentActionResponse
  initialPreferences: ChatSessionPreference
  initialSessions: ListChatSessionsResponse
  initialPinnedSessions?: ListChatSessionsResponse
  workspaceId: string
  workspacePath: WorkspacePath
}

export const chatDeletionSource = nanoid()

export const chatSessionKeys = {
  preference: (workspaceId: string) => ["chatSessionPreference", workspaceId] as const,
  workspace: (workspaceId: string) => ["chatSessions", workspaceId] as const,
  list: (workspaceId: string, preferences: ChatSessionPreference, timeZone: string) =>
    [
      "chatSessions",
      workspaceId,
      "list",
      preferences.agent_name,
      preferences.include_workflow_runs,
      preferences.participant_user_ids,
      preferences.group_by,
      timeZone,
    ] as const,
  group: (
    workspaceId: string,
    preferences: ChatSessionPreference,
    key: string,
    search: string,
    timeZone: string,
    activeAgentName: string | undefined,
    activeSessionId: string | undefined
  ) =>
    [
      "chatSessions",
      workspaceId,
      "group",
      key,
      preferences.agent_name,
      preferences.include_workflow_runs,
      preferences.participant_user_ids,
      search,
      timeZone,
      activeAgentName,
      activeSessionId,
    ] as const,
}

export function chatSessionsOptions(
  workspaceId: string,
  preferences: ChatSessionPreference,
  search: string,
  timeZone: string,
  activeAgentName: string | undefined,
  activeSessionId: string | undefined,
  userId: string,
  shelf: ChatSessionShelf
) {
  const queryKey = [
    ...chatSessionKeys.list(workspaceId, preferences, timeZone),
    userId,
    shelf,
    {
      search,
      activeAgentName: preferences.group_by === "none" ? undefined : activeAgentName,
      activeSessionId: preferences.group_by === "none" ? undefined : activeSessionId,
    },
  ] as const
  return infiniteQueryOptions({
    queryKey,
    initialPageParam: undefined,
    queryFn: async ({
      pageParam,
      signal,
    }: {
      pageParam: string | undefined
      signal: AbortSignal
    }) => {
      const result = await listChatSessions({
        baseUrl: await getGatewayBaseURL(),
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
        query: {
          shelf,
          agent_name: preferences.agent_name ?? undefined,
          include_workflow_runs: preferences.include_workflow_runs,
          group_by: preferences.group_by,
          search: search || undefined,
          time_zone: preferences.group_by === "date" ? timeZone : undefined,
          active_agent_name: preferences.group_by === "none" ? undefined : activeAgentName,
          active_session_id: preferences.group_by === "none" ? undefined : activeSessionId,
          limit: pageParam ? 25 : 10,
          include_filter_options: shelf === "active" && pageParam === undefined,
          page_token: pageParam,
          participant_user_id: preferences.participant_user_ids,
        },
        signal,
      })
      if (result.error) throw result.error
      return { ...result.data, search }
    },
    getNextPageParam: (page) => (page.has_next_page ? page.next_page_token : undefined),

    // Search and selection can retain rows while pending. Filters and shelves
    // remain separate so their rows never cross authorization or filter scopes.
    placeholderData: (previous, query) =>
      query && hashKey(query.queryKey.slice(0, -1)) === hashKey(queryKey.slice(0, -1))
        ? previous
        : undefined,
    staleTime: Infinity,
  })
}

export async function removeChatSessionFromCache(
  queryClient: QueryClient,
  workspaceId: string,
  session: Pick<ChatSession, "agent_name" | "session_id">,
  keepShelf?: ChatSessionShelf
) {
  const queryKey = chatSessionKeys.workspace(workspaceId)
  await queryClient.cancelQueries({ queryKey })
  queryClient.setQueriesData<InfiniteData<ListChatSessionsResponse>>(
    {
      queryKey,
      predicate: (query) => query.queryKey[2] === "list" && query.queryKey.at(-2) !== keepShelf,
    },
    (current) =>
      current && {
        ...current,
        pages: current.pages.map((page) => ({
          ...page,
          sessions: page.sessions.filter(
            (entry) =>
              entry.agent_name !== session.agent_name || entry.session_id !== session.session_id
          ),
          groups: page.groups.map((group) => ({
            ...group,
            sessions: group.sessions.filter(
              (entry) =>
                entry.agent_name !== session.agent_name || entry.session_id !== session.session_id
            ),
          })),
        })),
      }
  )
  queryClient.setQueriesData<InfiniteData<ChatSessionGroup>>(
    { queryKey, predicate: (query) => query.queryKey[2] === "group" && keepShelf !== "active" },
    (current) =>
      current && {
        ...current,
        pages: current.pages.map((page) => ({
          ...page,
          sessions: page.sessions.filter(
            (entry) =>
              entry.agent_name !== session.agent_name || entry.session_id !== session.session_id
          ),
        })),
      }
  )
}

type SessionScope = Pick<
  NavSessionsProps,
  "userId" | "workspaceId" | "workspaceType" | "workspacePath"
>
export const SessionContext = createContext<SessionScope | null>(null)
