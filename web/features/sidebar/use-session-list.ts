import { useRouter } from "@bprogress/next/app"
import {
  hashKey,
  queryOptions,
  useInfiniteQuery,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query"
import { nanoid } from "nanoid"
import { useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react"
import { usePathname, useSearchParams } from "next/navigation"
import { toast } from "sonner"
import type { ProjectActions } from "@/features/coding/projects"
import { sessionDrafts, useSessionDrafts, type SessionDraft } from "@/features/chat/drafts"
import { useHasVisibleChat } from "@/features/chat/display"
import { watchedSessionQueries } from "@/features/chat/session-deletion"
import { chatSessionWatchOptions } from "@/features/chat/thread"
import { watchAgentsQueryOptions } from "@/components/agent-readiness"
import { removeSessionState } from "@/features/chat/use-opencode-chat"
import { useSidebar } from "@/components/ui/sidebar"
import { guessTimeZone } from "@/lib/format"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import {
  getChatSessionPreference,
  listCodingProjects,
  updateChatSessionPreference,
  type CodingProject,
  type ChatSession,
  type ChatSessionPreference,
} from "@/lib/gateway/client"
import {
  type NavSessionsProps,
  chatDeletionSource,
  chatSessionKeys,
  chatSessionsOptions,
  removeChatSessionFromCache,
} from "./session-queries"
import { useSessionListMotion } from "./use-session-list-motion"

function subscribeExpansion(listener: () => void) {
  window.addEventListener("storage", listener)
  return () => window.removeEventListener("storage", listener)
}

const subscribeTimeZone = () => () => {}

type PreferenceMutation = {
  next: ChatSessionPreference
  key: readonly [...ReturnType<typeof chatSessionKeys.preference>, string]
  version: number
  save: { version: number; value: ChatSessionPreference }
}

export function useSessionList({
  userId,
  projectActions,
  agents,
  initialPreferences,
  initialSessions,
  initialPinnedSessions,
  workspaceId,
  workspaceType,
  workspacePath,
}: NavSessionsProps & { projectActions?: ProjectActions }) {
  const queryClient = useQueryClient()
  const router = useRouter()
  const hasVisibleChat = useHasVisibleChat()
  const path = usePathname()
  const [initialPath] = useState(path)
  const query = useSearchParams()
  const { isMobile, setOpenMobile } = useSidebar()
  const draftScope = `${userId}:${workspaceId}`
  const drafts = useSessionDrafts(draftScope)
  const discardDraft = (draft: SessionDraft) => {
    if (sessionDrafts.get(draftScope, draft.id)?.submission) return
    void navigator.locks.request(
      `agentz-draft:${JSON.stringify([draftScope, draft.id])}`,
      { ifAvailable: true },
      (lock) => {
        if (!lock) {
          toast.error("This draft is being sent in another tab")
          return
        }
        sessionDrafts.remove(draftScope, draft.id)
        queryClient.removeQueries({
          ...queryOptions({
            queryKey: ["chatDraft", workspaceId, draft.agentName, userId, draft.id],
          }),
          exact: true,
        })
        if (query.get("draft") !== draft.id) return
        const search = new URLSearchParams({ agent: draft.agentName, draft: nanoid() })
        window.history.pushState(null, "", `${workspacePath}/sessions/new?${search}`)
      }
    )
  }
  const [pickingProject, setPickingProject] = useState(false)
  const [searchOpen, setSearchOpen] = useState(false)
  const [searchText, setSearchText] = useState("")
  const [search, setSearch] = useState("")
  const [dateBoundary, setDateBoundary] = useState(0)
  const [groupExpansion, setGroupExpansion] = useState<Map<string, boolean>>(() => new Map())
  const expansionKey = `coding-projects:${draftScope}`
  const savedExpansion = useSyncExternalStore(
    subscribeExpansion,
    () => {
      try {
        return window.localStorage.getItem(expansionKey) ?? "{}"
      } catch {
        return "{}"
      }
    },
    () => "{}"
  )
  const projectExpansion = useMemo<Record<string, boolean>>(() => {
    try {
      return JSON.parse(savedExpansion)
    } catch {
      return {}
    }
  }, [savedExpansion])
  const searchInput = useRef<HTMLInputElement>(null)
  const searchTrigger = useRef<HTMLButtonElement>(null)
  const trimmedSearch = searchText.trim()
  const searchLength = Array.from(trimmedSearch).length
  const sessionPrefix = `${workspacePath}/agents/`
  const sessionPath = path.startsWith(sessionPrefix)
    ? path.slice(sessionPrefix.length).split("/")
    : []
  const [encodedAgentName, sessionSegment, encodedSessionId] = sessionPath
  const activeAgentName =
    sessionSegment === "sessions" && encodedAgentName && encodedSessionId
      ? decodeURIComponent(encodedAgentName)
      : undefined
  const activeSessionId =
    sessionSegment === "sessions" && encodedAgentName && encodedSessionId
      ? decodeURIComponent(encodedSessionId)
      : undefined

  useEffect(() => {
    if (!searchOpen) return
    searchInput.current?.focus()
  }, [searchOpen])

  useEffect(() => {
    const timer = window.setTimeout(
      () =>
        setSearch(
          searchLength === 0 || (searchLength >= 3 && searchLength <= 200) ? trimmedSearch : ""
        ),
      250
    )
    return () => window.clearTimeout(timer)
  }, [searchLength, trimmedSearch])

  const querySearch = trimmedSearch === search ? search : ""
  const preferenceKey = [...chatSessionKeys.preference(workspaceId), userId] as const
  const preference = useQuery({
    ...queryOptions({
      queryKey: preferenceKey,
      queryFn: async () => {
        const result = await getChatSessionPreference({
          baseUrl: await getGatewayBaseURL(),
          headers: { "X-AgentZ-Workspace-ID": workspaceId },
        })
        if (result.error) throw result.error
        return result.data
      },
      staleTime: Infinity,
    }),
    initialData: initialPreferences,
  })
  const preferences = preference.data
  const dateGrouping = preferences.group_by === "date"
  const getTimeZone = useSyncExternalStore(
    subscribeTimeZone,
    () => (dateGrouping ? guessTimeZone : null),
    () => null
  )
  const timeZone = useMemo(() => getTimeZone?.() ?? "", [getTimeZone])
  const preferenceSaves = useRef(new Map<string, PreferenceMutation["save"]>())
  const projects = useQuery(
    queryOptions({
      queryKey: ["chatSessions", workspaceId, "projects", userId],
      queryFn: async ({ signal }) => {
        const result = await listCodingProjects({
          baseUrl: await getGatewayBaseURL(),
          headers: { "X-AgentZ-Workspace-ID": workspaceId },
          signal,
        })
        if (result.error) throw result.error
        return result.data
      },
      enabled: workspaceType === "coding",
      staleTime: Infinity,
    })
  )
  const agentQuery = useQuery({
    ...watchAgentsQueryOptions(workspaceId, agents.agents ?? []),
    enabled: agents.agents !== undefined,
  })
  const availableAgents = agentQuery.data ?? agents.agents ?? []
  const matchesInitialPreferences =
    preferences.agent_name === initialPreferences.agent_name &&
    preferences.include_workflow_runs === initialPreferences.include_workflow_runs &&
    preferences.group_by === initialPreferences.group_by &&
    preferences.participant_user_ids.length === initialPreferences.participant_user_ids.length &&
    preferences.participant_user_ids.every(
      (id, index) => id === initialPreferences.participant_user_ids[index]
    )
  const watch = useQuery(chatSessionWatchOptions(workspaceId, userId))
  const sessions = useInfiniteQuery({
    ...chatSessionsOptions(
      workspaceId,
      preferences,
      querySearch,
      timeZone,
      activeAgentName,
      activeSessionId,
      userId,
      "active"
    ),
    enabled:
      trimmedSearch === querySearch &&
      (searchLength === 0 || (searchLength >= 3 && searchLength <= 200)) &&
      (preferences.group_by !== "date" || timeZone !== ""),
    initialData:
      !watch.data &&
      path === initialPath &&
      matchesInitialPreferences &&
      querySearch === "" &&
      preferences.group_by !== "date" &&
      (preferences.group_by === "none" ||
        (activeAgentName === undefined && activeSessionId === undefined))
        ? { pages: [{ ...initialSessions, search: "" }], pageParams: [undefined] }
        : undefined,
  })
  const pinned = useInfiniteQuery({
    ...chatSessionsOptions(
      workspaceId,
      { ...preferences, group_by: "none" },
      querySearch,
      "",
      undefined,
      undefined,
      userId,
      "pinned"
    ),
    enabled:
      trimmedSearch === querySearch &&
      (searchLength === 0 || (searchLength >= 3 && searchLength <= 200)),
    initialData:
      !watch.data &&
      path === initialPath &&
      matchesInitialPreferences &&
      querySearch === "" &&
      initialPinnedSessions
        ? { pages: [{ ...initialPinnedSessions, search: "" }], pageParams: [undefined] }
        : undefined,
  })
  const pinnedSessions = pinned.data?.pages.flatMap((page) => page.sessions) ?? []
  const activePinned = pinnedSessions.some(
    (session) => session.agent_name === activeAgentName && session.session_id === activeSessionId
  )
  const pinnedList = useSessionListMotion(
    pinnedSessions.map((session) => `${session.agent_name}:${session.session_id}`).join("\0")
  )
  const mutation = useMutation({
    scope: { id: `chat-preferences:${userId}:${workspaceId}` },
    mutationFn: async ({ next, key }: PreferenceMutation) => {
      const result = await updateChatSessionPreference({
        baseUrl: await getGatewayBaseURL(),
        headers: { "X-AgentZ-Workspace-ID": key[1] },
        body: next,
      })
      if (result.error) throw result.error
      return result.data
    },
    onError: (_, { key, save, version }) => {
      if (save.version !== version) return
      queryClient.setQueryData(key, save.value)
      toast.error("Could not save chat filters")
    },
    onSuccess: (value, { key, save, version }) => {
      save.value = value
      if (save.version !== version) return
      queryClient.setQueryData(key, value)
    },
  })
  useEffect(() => {
    const channel = new BroadcastChannel(`chatSessionDeletion:${workspaceId}`)
    channel.onmessage = (
      event: MessageEvent<Pick<ChatSession, "agent_name" | "session_id"> & { source?: string }>
    ) => {
      if (event.data.source === chatDeletionSource) return
      void removeSessionState(
        queryClient,
        event.data.agent_name,
        workspaceId,
        event.data.session_id
      )
      void removeChatSessionFromCache(queryClient, workspaceId, event.data)
    }
    return () => channel.close()
  }, [queryClient, workspaceId])

  useEffect(() => {
    if (!watch.data) return
    // A draft has no native chat stream. Mark inactive snapshots uncertain so
    // returning to them validates changes made by other users while away.
    void queryClient.invalidateQueries({
      type: "inactive",
      predicate: (query) =>
        query.queryKey[0] === "opencode" &&
        query.queryKey[2] === workspaceId &&
        (query.queryKey[1] === "sessionInfo" || query.queryKey[1] === "sessionMessages"),
      refetchType: "none",
    })
    void queryClient.invalidateQueries(
      watchedSessionQueries(queryClient, workspaceId, "chatInputs", "chatBackground")
    )
    // Invalidation alone deduplicates an initial request without cached data.
    // Cancel it first so a response from before the event cannot win the race.
    void queryClient
      .cancelQueries({ queryKey: chatSessionKeys.workspace(workspaceId) })
      .then(() => {
        // Inactive filter/shelf variants cannot display rows known to be
        // uncertain. The displayed list and transcript previews stay cached.
        queryClient.removeQueries({
          queryKey: chatSessionKeys.workspace(workspaceId),
          type: "inactive",
        })
        return queryClient.invalidateQueries({ queryKey: chatSessionKeys.workspace(workspaceId) })
      })
  }, [queryClient, watch.data, workspaceId])

  useEffect(() => {
    if (preferences.group_by !== "date" || timeZone === "") return
    const now = new Date()
    const midnight = new Date(now)
    midnight.setHours(24, 0, 0, 0)
    const timer = window.setTimeout(() => {
      void queryClient.invalidateQueries({ queryKey: chatSessionKeys.workspace(workspaceId) })
      setDateBoundary(midnight.getTime())
    }, midnight.getTime() - now.getTime())
    return () => window.clearTimeout(timer)
  }, [dateBoundary, preferences.group_by, queryClient, timeZone, workspaceId])

  const updatePreferences = (update: (current: ChatSessionPreference) => ChatSessionPreference) => {
    const previous = queryClient.getQueryData<ChatSessionPreference>(preferenceKey) ?? preferences
    const next = update(previous)
    const key = hashKey(preferenceKey)
    const save = preferenceSaves.current.get(key) ?? { version: 0, value: previous }
    preferenceSaves.current.set(key, save)
    const version = ++save.version
    queryClient.setQueryData(preferenceKey, next)
    mutation.mutate({ next, key: preferenceKey, save, version })
  }
  const rows = sessions.data?.pages.flatMap((page) => page.sessions) ?? []

  const groups = sessions.data?.pages[0]?.groups ?? []
  const participantFilters =
    sessions.data?.pages[0]?.participant_filters ?? initialSessions.participant_filters
  const activeFilterCount =
    (preferences.agent_name ? 1 : 0) +
    preferences.participant_user_ids.length +
    (preferences.include_workflow_runs ? 1 : 0)
  const searchTooShort = searchLength > 0 && searchLength < 3
  const searchTooLong = searchLength > 200
  const searchInvalid = searchTooShort || searchTooLong
  const searchSettling = searchLength >= 3 && searchLength <= 200 && trimmedSearch !== querySearch
  let emptyMessage = "No active chats"
  if (querySearch !== "" || activeFilterCount > 0) emptyMessage = "No matching chats"
  if (searchSettling || sessions.isPlaceholderData) emptyMessage = "Searching chats…"
  const list = useSessionListMotion(
    rows.map((session) => `${session.agent_name}:${session.session_id}`).join("\0"),
    preferences.group_by === "none" && !sessions.isPending && !searchInvalid
  )

  const newProjectChat = async (project: CodingProject) => {
    const usable = availableAgents.filter((agent) => agent.capabilities.use)
    const agent =
      usable.find((agent) => agent.name === project.last_agent_name) ??
      usable.find((agent) => agent.name === preferences.last_agent_name) ??
      usable[0]
    const draft = await sessionDrafts.start(draftScope, project.id, agent?.name ?? "")
    try {
      window.localStorage.setItem(
        expansionKey,
        JSON.stringify({ ...projectExpansion, [project.id]: true })
      )
      window.dispatchEvent(new StorageEvent("storage", { key: expansionKey }))
    } catch {
      toast.error("Could not remember expanded projects")
    }
    setPickingProject(false)
    setOpenMobile(false)
    router.push(
      `${workspacePath}/sessions/new?${new URLSearchParams({ project: project.id, draft: draft.id })}`
    )
  }
  return {
    toolbar: {
      projectActions,
      workspaceId,
      workspaceType,
      workspacePath,
      router,
      hasVisibleChat,
      query,
      isMobile,
      draftScope,
      setPickingProject,
      searchOpen,
      setSearchOpen,
      searchTrigger,
      activeAgentName,
      activeSessionId,
      preferences,
      projects,
      availableAgents,
      updatePreferences,
      participantFilters,
      activeFilterCount,
      newProjectChat,
    },
    results: {
      projectActions,
      workspaceType,
      workspacePath,
      hasVisibleChat,
      path,
      query,
      setOpenMobile,
      drafts,
      discardDraft,
      pickingProject,
      setPickingProject,
      searchOpen,
      setSearchOpen,
      searchText,
      setSearchText,
      setSearch,
      timeZone,
      groupExpansion,
      setGroupExpansion,
      expansionKey,
      projectExpansion,
      searchInput,
      searchTrigger,
      searchLength,
      activeAgentName,
      activeSessionId,
      querySearch,
      preferences,
      projects,
      availableAgents,
      sessions,
      pinned,
      pinnedSessions,
      activePinned,
      pinnedList,
      rows,
      groups,
      searchTooShort,
      searchTooLong,
      searchInvalid,
      searchSettling,
      emptyMessage,
      list,
      newProjectChat,
    },
  }
}
export type SessionListState = ReturnType<typeof useSessionList>
