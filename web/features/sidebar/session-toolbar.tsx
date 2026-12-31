import type { Route } from "next"
import dynamic from "next/dynamic"
import {
  Activity,
  Bot,
  CalendarDays,
  FolderGit2,
  Layers3,
  ListFilter,
  Rows3,
  Search,
  Settings2,
  SquarePen,
} from "lucide-react"
import { toast } from "sonner"
import { sessionDrafts } from "@/features/chat/drafts"
import { AgentAvatar } from "@/components/interior/agent-presence"
import { Button } from "@/components/ui/button"
import { Switch } from "@/components/ui/switch"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Field, FieldGroup, FieldLabel } from "@/components/ui/field"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { getCodingThread } from "@/lib/gateway/client"
import { type SessionListState } from "./use-session-list"

const MultiSelectDropdown = dynamic(
  () => import("@/components/ui/multi-select-dropdown").then((m) => m.MultiSelectDropdown),
  { loading: () => null }
)

const allAgentsValue = "__all_agents__"
export function SessionToolbar({
  setOpenMobile,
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
}: SessionListState["toolbar"]) {
  const grouping = (
    <DropdownMenuRadioGroup value={preferences.group_by}>
      {(
        [
          ["date", "Date", CalendarDays],
          ["agent", "Agent", Bot],
          ["status", "State", Activity],
          ["project", "Project", FolderGit2],
        ] as const
      ).map(([value, label, Icon]) =>
        value === "project" && workspaceType !== "coding" ? null : (
          <DropdownMenuRadioItem
            key={value}
            onSelect={() => updatePreferences((current) => ({ ...current, group_by: value }))}
            value={value}
          >
            <Icon aria-hidden="true" />
            {label}
          </DropdownMenuRadioItem>
        )
      )}
      <DropdownMenuSeparator />
      <DropdownMenuRadioItem
        onSelect={() => updatePreferences((current) => ({ ...current, group_by: "none" }))}
        value="none"
      >
        <Rows3 aria-hidden="true" />
        None
      </DropdownMenuRadioItem>
    </DropdownMenuRadioGroup>
  )
  const filters = (
    <FieldGroup className="gap-4">
      <Field className="gap-1.5">
        <FieldLabel htmlFor="chat-agent-filter">Agent</FieldLabel>
        <Select
          value={preferences.agent_name ?? allAgentsValue}
          onValueChange={(agentName) =>
            updatePreferences((current) => ({
              ...current,
              agent_name: agentName === allAgentsValue ? null : agentName,
            }))
          }
        >
          <SelectTrigger className="w-full" id="chat-agent-filter">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectGroup>
              <SelectItem value={allAgentsValue}>
                <Bot />
                All agents
              </SelectItem>
              {availableAgents.map((agent) => (
                <SelectItem key={agent.name} value={agent.name}>
                  <AgentAvatar appearance={agent.appearance} />
                  {agent.name}
                </SelectItem>
              ))}
            </SelectGroup>
          </SelectContent>
        </Select>
      </Field>
      <Field className="gap-1.5">
        <FieldLabel htmlFor="chat-people-filter">People in chat</FieldLabel>
        <MultiSelectDropdown
          contentClassName="w-(--radix-popover-trigger-width) min-w-0"
          disabled={participantFilters.length === 0}
          emptyMessage="No people found."
          id="chat-people-filter"
          onValueChangeAction={(participantUserIds) =>
            updatePreferences((current) => ({
              ...current,
              participant_user_ids: participantUserIds,
            }))
          }
          options={participantFilters.map((participant) => {
            const label = participant.name || participant.email
            return {
              image: participant.image,
              initials: label.slice(0, 1).toUpperCase(),
              label,
              value: participant.id,
            }
          })}
          placeholder={participantFilters.length === 0 ? "No participants yet" : "All people"}
          searchPlaceholder="Search people..."
          value={preferences.participant_user_ids}
        />
      </Field>
      {workspaceType !== "coding" && (
        <>
          <DropdownMenuSeparator className="-mx-3 w-[calc(100%+1.5rem)]" />
          <Field orientation="horizontal">
            <Switch
              checked={preferences.include_workflow_runs}
              id="chat-workflow-filter"
              onCheckedChange={(checked) =>
                updatePreferences((current) => ({
                  ...current,
                  include_workflow_runs: checked,
                }))
              }
            />
            <FieldLabel htmlFor="chat-workflow-filter">Show workflow run chats</FieldLabel>
          </Field>
        </>
      )}
    </FieldGroup>
  )
  return (
    <div className="flex shrink-0 items-center gap-1 border-t border-sidebar-border px-(--sidebar-content-inset) pt-2 pb-1">
      <Button
        className="h-8 min-w-0 flex-1 justify-start gap-2 rounded-md px-2 text-sm font-semibold text-sidebar-foreground shadow-none hover:bg-sidebar-accent hover:text-sidebar-accent-foreground focus-visible:bg-sidebar-accent focus-visible:text-sidebar-accent-foreground"
        data-tour="new-chat"
        onClick={async (event) => {
          if (projectActions) {
            const available = projects.data ?? (await projects.refetch()).data
            if (!available) {
              toast.error("Could not load projects")
              return
            }
            if (!available.length) {
              projectActions.add()
              return
            }
            if (available.length > 1 && !event.shiftKey) {
              setPickingProject(true)
              return
            }
            let projectId = query.get("project")
            if (event.shiftKey && activeAgentName && activeSessionId) {
              const thread = await getCodingThread({
                baseUrl: await getGatewayBaseURL(),
                headers: { "X-AgentZ-Workspace-ID": workspaceId },
                path: { agentName: activeAgentName, sessionId: activeSessionId },
              })
              if (thread.error) {
                toast.error("Could not load the active project")
                return
              }
              projectId = thread.data.worktree.project_id
            }
            const project = available.find((project) => project.id === projectId) ?? available[0]
            if (project) void newProjectChat(project)
            return
          }
          const agent =
            preferences.last_agent_name ?? activeAgentName ?? availableAgents[0]?.name ?? ""
          const draft = await sessionDrafts.start(draftScope, "", agent)
          const search = new URLSearchParams({ draft: draft.id })
          if (agent) search.set("agent", agent)
          const path = `${workspacePath}/sessions/new?${search}` as Route
          setOpenMobile(false)
          if (hasVisibleChat()) {
            window.history.pushState(null, "", path)
            return
          }
          router.push(path, { showProgress: false })
        }}
        size="sm"
        variant="ghost"
      >
        <SquarePen aria-hidden="true" className="text-primary" />
        New chat
      </Button>
      {projectActions && preferences.group_by === "project" ? (
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label="Add project"
          title="Add project"
          onClick={projectActions.add}
        >
          <FolderGit2 className="size-4" />
        </Button>
      ) : null}
      <Button
        aria-label="Search chats"
        ref={searchTrigger}
        data-tour="search-chats"
        aria-pressed={searchOpen}
        className="size-8 rounded-md border-0 bg-transparent text-sidebar-muted-foreground shadow-none hover:bg-sidebar-accent hover:text-sidebar-accent-foreground focus-visible:bg-sidebar-accent focus-visible:text-sidebar-accent-foreground aria-pressed:bg-sidebar-accent aria-pressed:text-sidebar-accent-foreground"
        onClick={() => setSearchOpen(true)}
        size="icon-sm"
        variant="ghost"
      >
        <Search aria-hidden="true" />
      </Button>
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            aria-label={
              activeFilterCount === 0
                ? "Chat list options"
                : `Chat list options, ${activeFilterCount} active filters`
            }
            className="relative size-8 rounded-md border-0 bg-transparent text-sidebar-muted-foreground shadow-none hover:bg-sidebar-accent hover:text-sidebar-accent-foreground focus-visible:bg-sidebar-accent focus-visible:text-sidebar-accent-foreground aria-expanded:bg-sidebar-accent aria-expanded:text-sidebar-accent-foreground"
            size="icon-sm"
            variant="ghost"
          >
            <Settings2 aria-hidden="true" />
            {activeFilterCount > 0 ? (
              <span
                aria-hidden="true"
                className="pointer-events-none absolute -top-1 -right-1 z-10 grid h-4 min-w-4 place-items-center rounded-full bg-primary px-1 text-[11px] font-semibold text-primary-foreground"
              >
                {activeFilterCount}
              </span>
            ) : null}
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent
          align="start"
          className="w-72 md:w-56"
          side={isMobile ? "bottom" : "right"}
          sideOffset={8}
        >
          {isMobile ? (
            <>
              <DropdownMenuLabel>Group by</DropdownMenuLabel>
              {grouping}
              <DropdownMenuSeparator />
              <DropdownMenuLabel>Filters</DropdownMenuLabel>
              <div className="p-2">{filters}</div>
            </>
          ) : (
            <DropdownMenuGroup>
              <DropdownMenuSub>
                <DropdownMenuSubTrigger>
                  <Layers3 aria-hidden="true" className="text-muted-foreground" />
                  <span className="min-w-0 flex-1">Group by</span>
                  <span className="truncate text-muted-foreground capitalize">
                    {preferences.group_by === "status" ? "State" : preferences.group_by}
                  </span>
                </DropdownMenuSubTrigger>
                <DropdownMenuSubContent className="w-44" sideOffset={4}>
                  {grouping}
                </DropdownMenuSubContent>
              </DropdownMenuSub>
              <DropdownMenuSub>
                <DropdownMenuSubTrigger>
                  <ListFilter aria-hidden="true" className="text-muted-foreground" />
                  <span className="flex min-w-0 flex-1 items-center gap-1.5">
                    Filters
                    {activeFilterCount > 0 ? (
                      <span className="grid h-4 min-w-4 place-items-center rounded bg-foreground/10 px-1 text-[11px] font-medium text-foreground tabular-nums">
                        {activeFilterCount}
                      </span>
                    ) : null}
                  </span>
                  {activeFilterCount === 0 ? (
                    <span className="text-muted-foreground">None</span>
                  ) : null}
                </DropdownMenuSubTrigger>
                <DropdownMenuSubContent
                  className="max-h-[calc(100dvh-1rem)] w-72 overflow-y-auto p-3"
                  sideOffset={4}
                >
                  {filters}
                </DropdownMenuSubContent>
              </DropdownMenuSub>
            </DropdownMenuGroup>
          )}
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}
