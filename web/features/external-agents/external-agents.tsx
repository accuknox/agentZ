"use client"

import { useMemo, useState, useTransition } from "react"
import { type ColumnDef, type ExpandedState, useTable } from "@tanstack/react-table"
import {
  experimental_streamedQuery as streamedQuery,
  queryOptions,
  useQuery,
  useQueryClient,
  keepPreviousData,
} from "@tanstack/react-query"
import {
  Activity,
  Brain,
  Bot,
  BotMessageSquare,
  Cable,
  ChevronRight,
  Cloud,
  Fingerprint,
  MoreHorizontal,
  RefreshCw,
  Pencil,
  Pause,
  Play,
  Plus,
  TriangleAlert,
  Trash2,
  Unplug,
} from "lucide-react"
import { toast } from "sonner"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
} from "@/components/admin-data-grid"
import { LensSourceIcon } from "@/components/lens-source-options"
import { UserIdentity } from "@/components/ui/avatar"
import { TruncatedText } from "@/components/ui/tooltip"
import { Badge } from "@/components/ui/badge"
import { Status, statuses } from "@/components/status"
import { Button } from "@/components/ui/button"
import { RequestError } from "@/components/request-error"
import { HoldToConfirm } from "@/components/interior/hold-to-confirm"
import { LoadingButton } from "@/components/interior/loading-button"
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogDescription,
  DialogFooter,
} from "@/components/ui/dialog"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { RelativeDateTime } from "@/components/ui/table"
import { copilotStudioOptions } from "./copilot-query"
import dynamic from "next/dynamic"
import { agentKinds } from "./agent-kinds"
import type { CopilotStudioEnvironment, ExternalAgent } from "@/data/external-agents"
import { TablePagination } from "@/components/table-pagination"
import { Skeleton } from "@/components/ui/skeleton"
import type { OrganizationSummary } from "@/data/organizations"
import { watchExternalAgents, type Workspace, listCopilotStudioAgents } from "@/lib/gateway/client"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { cn } from "@/lib/utils"
import {
  changeExternalAgentAction,
  deleteCopilotStudioAction,
  setCopilotStudioEnabledAction,
} from "./actions"

import { loadAgents } from "./agent-query"
import { browserCall } from "@/lib/gateway/call"

import type { ExternalAgentEditorState } from "./external-agent-sheets"
const ExternalAgentEditor = dynamic(
  () => import("./external-agent-sheets").then((m) => m.ExternalAgentEditor),
  { loading: () => null }
)
const ExternalAgentDetails = dynamic(
  () => import("./external-agent-sheets").then((m) => m.ExternalAgentDetails),
  { loading: () => null }
)
const layout = {
  name: { minWidth: 184, contentMaxWidth: 300, lines: 2 },
  user: { minWidth: 200, contentMaxWidth: 260, hiddenBelow: "@2xl", lines: 2 },
  status: { minWidth: 140, width: 160 },
  access: { minWidth: 180, contentMaxWidth: 260, hiddenBelow: "@4xl" },
  created: { minWidth: 120, width: 140, hiddenBelow: "@5xl" },
  actions: { minWidth: 64, width: 64, align: "end" },
} satisfies Record<string, AdminColumnLayout>

type ExternalAgentRow =
  | { kind: "agent"; agent: ExternalAgent }
  | { kind: "copilot-studio"; environment: CopilotStudioEnvironment }

type ExternalAgentActionsProps = {
  agent: ExternalAgent
  pending: boolean
  onRename: (agent: ExternalAgent) => void
  onChange: (agent: ExternalAgent, operation: "disconnect" | "reconnect" | "delete") => void
}

export function ExternalAgents({
  orgSlug,
  workspaceSlug,
  workspace,
  organization,
  agents,
  integrations,
  delegationEnabled,
}: {
  orgSlug: string
  workspaceSlug: string
  workspace: Workspace
  organization: OrganizationSummary
  agents: ExternalAgent[]
  integrations: CopilotStudioEnvironment[]
  delegationEnabled: boolean
}) {
  "use no memo"

  const [selectedId, setSelectedId] = useState<string>()
  const [editor, setEditor] = useState<ExternalAgentEditorState>()
  const [expanded, setExpanded] = useState<ExpandedState>({})
  const [deletingEnvironment, setDeletingEnvironment] = useState<CopilotStudioEnvironment>()
  const [confirmation, setConfirmation] = useState<{
    agent: ExternalAgent
    operation: "disconnect" | "reconnect" | "delete"
  }>()
  const [pending, startTransition] = useTransition()
  const confirmationText = {
    delete: {
      title: "Delete agent?",
      description:
        "Permanently delete this agent, its traces and conversations, and revoke its AgentZ identity and access.",
      label: "Delete agent",
      success: "Agent deleted",
    },
    disconnect: {
      title: "Disconnect agent?",
      description: "Stop accepting new requests from this agent. You can reconnect it later.",
      label: "Disconnect",
      success: "Agent disconnected",
    },
    reconnect: {
      title: "Reconnect agent?",
      description:
        "Resume Copilot Studio callbacks for this agent. Its environment connection must also be enabled.",
      label: "Reconnect",
      success: "Agent reconnected",
    },
  }[confirmation?.operation ?? "disconnect"]
  const queryClient = useQueryClient()
  const initialRows = { agents, integrations }
  const options = queryOptions({
    queryKey: ["watchExternalAgents", orgSlug, workspaceSlug, workspace.id],
    placeholderData: initialRows,
    queryFn: streamedQuery<typeof initialRows, typeof initialRows>({
      initialValue: initialRows,
      reducer: (_, rows) => rows,
      refetchMode: "reset",
      streamFn: async function* ({ signal }) {
        const result = await watchExternalAgents({
          baseUrl: await getGatewayBaseURL(),
          headers: { "X-AgentZ-Workspace-ID": workspace.id },
          signal,
        })
        for await (const _ of result.stream) {
          void queryClient.invalidateQueries({
            predicate: (query) => query.meta?.externalAgentScope === `${orgSlug}/${workspaceSlug}`,
          })
          yield await loadAgents(orgSlug, workspaceSlug, signal)
        }
        if (!signal.aborted) throw new Error("External agent updates disconnected.")
      },
    }),
    refetchOnMount: "always",
    refetchOnReconnect: "always",
    refetchOnWindowFocus: false,
    retry: true,
    retryDelay: (attempt) => Math.min(1000 * 2 ** attempt, 10_000),
    staleTime: Infinity,
  })
  const query = useQuery(options)
  const data = query.data ?? initialRows
  const rows = useMemo<ExternalAgentRow[]>(
    () => [
      ...data.agents.map((agent): ExternalAgentRow => ({ kind: "agent", agent })),
      ...data.integrations.map((environment): ExternalAgentRow => ({
        kind: "copilot-studio",
        environment,
      })),
    ],
    [data]
  )
  const agentActions = useMemo<Omit<ExternalAgentActionsProps, "agent">>(
    () => ({
      pending,
      onRename: (agent) => setEditor({ kind: "agent", agent }),
      onChange: (agent, operation) => setConfirmation({ agent, operation }),
    }),
    [pending]
  )
  const columns = useMemo<ColumnDef<AdminTableFeatures, ExternalAgentRow>[]>(
    () => [
      {
        id: "name",
        header: "Agent",
        cell: ({ row }) => {
          const item = row.original
          if (item.kind === "copilot-studio") {
            const { environment } = item
            const count = environment.agentCount
            return (
              <div className="flex min-w-0 items-center gap-3">
                <LensSourceIcon kind="microsoft-copilot-studio" className="size-6 shrink-0" />
                <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                  <span className="truncate font-medium" title={environment.name}>
                    {environment.name}
                  </span>
                  <span className="truncate text-xs text-muted-foreground">
                    Microsoft Copilot Studio · {count} {count === 1 ? "agent" : "agents"}
                  </span>
                </div>
                <Button
                  variant="plain"
                  size="icon-sm"
                  className="shrink-0"
                  aria-label={`${row.getIsExpanded() ? "Collapse" : "Expand"} ${environment.name}`}
                  aria-expanded={row.getIsExpanded()}
                  aria-controls={`copilot-studio-agents-${environment.id}`}
                  onClick={(event) => {
                    event.stopPropagation()
                    row.toggleExpanded()
                  }}
                  onKeyDown={(event) => event.stopPropagation()}
                >
                  <ChevronRight
                    className={cn(
                      "transition-transform motion-reduce:transition-none",
                      row.getIsExpanded() && "rotate-90"
                    )}
                  />
                </Button>
              </div>
            )
          }
          const { agent } = item
          return (
            <div className="flex min-w-0 items-center gap-3">
              <LensSourceIcon kind={agent.kind} className="size-6 shrink-0" />
              <div className="flex min-w-0 flex-col gap-0.5">
                <span className="truncate font-medium" title={agent.name}>
                  {agent.name}
                </span>
                <span className="text-xs text-muted-foreground">{agentKinds[agent.kind]}</span>
              </div>
            </div>
          )
        },
      },
      {
        id: "user",
        header: "User",
        cell: ({ row }) => (
          <UserIdentity
            {...(row.original.kind === "agent"
              ? row.original.agent.user
              : row.original.environment.user)}
          />
        ),
      },
      {
        id: "status",
        header: "Status",
        cell: ({ row }) => {
          if (row.original.kind === "agent")
            return <ExternalAgentStatus agent={row.original.agent} />
          const { environment } = row.original
          let state: keyof typeof statuses.environment = "awaitingValidation"
          if (environment.validatedAt) state = "connected"
          if (environment.runtimeError) state = "failing"
          if (!environment.enabled) state = "paused"
          return (
            <Status
              {...statuses.environment[state]}
              message={environment.runtimeError ?? undefined}
            />
          )
        },
      },
      {
        id: "access",
        header: "Approved access",
        cell: ({ row }) => {
          if (row.original.kind === "copilot-studio")
            return (
              <Badge variant="secondary">
                <Cloud aria-hidden data-icon="inline-start" />
                Microsoft managed
              </Badge>
            )
          const { agent } = row.original
          return (
            <div className="flex flex-wrap gap-1.5">
              {agent.selection.models.length ? (
                <Badge variant="secondary">
                  <Brain aria-hidden data-icon="inline-start" />
                  {agent.selection.models.length}{" "}
                  {agent.selection.models.length === 1 ? "model" : "models"}
                </Badge>
              ) : null}
              {agent.selection.mcp.length ? (
                <Badge variant="secondary">
                  <Cable aria-hidden data-icon="inline-start" />
                  {agent.selection.mcp.length} MCP
                </Badge>
              ) : null}
              {!agent.selection.models.length && !agent.selection.mcp.length ? (
                <span className="text-muted-foreground">
                  {agent.connected ? "Identity only" : "No access granted"}
                </span>
              ) : null}
            </div>
          )
        },
      },
      {
        id: "created",
        header: "Added",
        cell: ({ row }) => (
          <RelativeDateTime
            value={
              row.original.kind === "agent"
                ? row.original.agent.createdAt
                : row.original.environment.createdAt
            }
          />
        ),
      },
      {
        id: "actions",
        header: () => <span className="sr-only">Actions</span>,
        cell: ({ row }) => {
          if (row.original.kind === "agent")
            return <ExternalAgentActions agent={row.original.agent} {...agentActions} />
          const { environment } = row.original
          if (!environment.canModify) return null
          return (
            <div
              onClick={(event) => event.stopPropagation()}
              onKeyDown={(event) => event.stopPropagation()}
            >
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <Button
                    variant="ghost"
                    size="icon"
                    disabled={agentActions.pending}
                    aria-label={`Actions for ${environment.name}`}
                  >
                    <MoreHorizontal aria-hidden />
                  </Button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end">
                  <DropdownMenuGroup>
                    <DropdownMenuItem
                      onSelect={() => setEditor({ kind: "copilot-studio", environment })}
                    >
                      <Pencil aria-hidden />
                      Manage connection
                    </DropdownMenuItem>
                    <DropdownMenuItem
                      disabled={agentActions.pending}
                      onSelect={() =>
                        startTransition(async () => {
                          const result = await setCopilotStudioEnabledAction(
                            orgSlug,
                            workspaceSlug,
                            environment.id,
                            !environment.enabled
                          )
                          if ("error" in result) {
                            toast.error(result.error)
                            return
                          }
                          queryClient.setQueryData(
                            copilotStudioOptions(
                              orgSlug,
                              workspaceSlug,
                              workspace.id,
                              environment.id
                            ).queryKey,
                            (data) => data && { ...data, integration: result.data }
                          )
                          toast.success(
                            environment.enabled ? "Connection disabled" : "Connection enabled"
                          )
                        })
                      }
                    >
                      {environment.enabled ? <Pause aria-hidden /> : <Play aria-hidden />}
                      {environment.enabled ? "Disable connection" : "Enable connection"}
                    </DropdownMenuItem>
                    <DropdownMenuItem
                      variant="destructive"
                      onSelect={() => setDeletingEnvironment(environment)}
                    >
                      <Trash2 aria-hidden />
                      Delete connection
                    </DropdownMenuItem>
                  </DropdownMenuGroup>
                </DropdownMenuContent>
              </DropdownMenu>
            </div>
          )
        },
      },
    ],
    [agentActions, orgSlug, workspaceSlug, workspace.id, queryClient]
  )
  const table = useTable({
    columns,
    data: rows,
    features: adminTableFeatures,
    getRowId: (row) =>
      row.kind === "agent" ? row.agent.clientId : `copilot-studio:${row.environment.id}`,
    getRowCanExpand: (row) => row.original.kind === "copilot-studio",
    state: { expanded },
    onExpandedChange: setExpanded,
    autoResetExpanded: false,
  })

  function confirmChange() {
    if (!confirmation) return
    const { agent, operation } = confirmation
    startTransition(async () => {
      const result = await changeExternalAgentAction(
        orgSlug,
        workspaceSlug,
        agent.clientId,
        operation
      )
      if ("error" in result) {
        toast.error(result.error)
        return
      }
      setConfirmation(undefined)
      if (operation === "delete") setSelectedId(undefined)
      toast.success(confirmationText.success)
    })
  }

  const createAction = workspace.capabilities.external_agents.create ? (
    <Button onClick={() => setEditor({ kind: "new" })}>
      <Plus aria-hidden="true" data-icon="inline-start" />
      Add external agent
    </Button>
  ) : undefined
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader title="External agents" actions={createAction} />
      {!delegationEnabled ? (
        <div className="px-4 md:px-6">
          <Alert variant="warning">
            <TriangleAlert aria-hidden="true" />
            <AlertDescription>
              Your organization has disabled external model and MCP access. An organization admin
              must enable resource delegation before you can grant access.
            </AlertDescription>
          </Alert>
        </div>
      ) : null}
      <AdminDataGrid
        ariaLabel="External agents"
        rows={rows}
        table={table}
        layout={layout}
        subRowClassName="p-0"
        onRowActivate={(row) => {
          if (row.kind === "copilot-studio") {
            setEditor({ kind: "copilot-studio", environment: row.environment })
            return
          }
          setSelectedId(row.agent.clientId)
        }}
        rowAriaLabel={(row) =>
          `Open ${row.kind === "agent" ? row.agent.name : row.environment.name}`
        }
        renderSubRow={(row) =>
          row.kind === "copilot-studio" &&
          table.getRow(`copilot-studio:${row.environment.id}`).getIsExpanded() ? (
            <CopilotStudioAgents
              environment={row.environment}
              orgSlug={orgSlug}
              workspaceSlug={workspaceSlug}
              workspaceId={workspace.id}
              actions={agentActions}
              onActivate={setSelectedId}
            />
          ) : null
        }
        emptyState={
          <AdministrationState
            icon={BotMessageSquare}
            kind={workspace.capabilities.external_agents.create ? "welcome" : "empty"}
            title="No external agents"
            description="Connect agents that run outside AgentZ to your workspace."
          />
        }
      />
      {editor ? (
        <ExternalAgentEditor
          workspaceId={workspace.id}
          editor={editor}
          canManageCopilotStudio={organization.superadmin || workspace.capabilities.administer}
          orgSlug={orgSlug}
          workspaceSlug={workspaceSlug}
          onClose={() => setEditor(undefined)}
          onSaved={(clientId) => {
            setEditor(undefined)
            setSelectedId(clientId)
          }}
        />
      ) : null}
      {selectedId && !editor ? (
        <ExternalAgentDetails
          clientId={selectedId}
          orgSlug={orgSlug}
          workspaceSlug={workspaceSlug}
          workspace={workspace}
          organization={organization}
          initialAgent={data.agents.find((agent) => agent.clientId === selectedId)}
          onClose={() => setSelectedId(undefined)}
        />
      ) : null}
      <Dialog
        open={!!deletingEnvironment}
        onOpenChange={(open) => {
          if (!open && !pending) setDeletingEnvironment(undefined)
        }}
      >
        <DialogContent className="[&_[data-slot=dialog-close]]:hidden">
          <DialogHeader>
            <DialogTitle>Delete Copilot Studio connection?</DialogTitle>
            <DialogDescription>
              Permanently delete {deletingEnvironment?.name} and all its discovered agents,
              including their traces, conversations, and agent-specific settings. This cannot be
              undone. Requests already running may finish.
            </DialogDescription>
          </DialogHeader>
          <Alert variant="warning">
            <TriangleAlert aria-hidden="true" />
            <AlertDescription>
              Remove the webhook in Microsoft Copilot Studio before deleting this connection. Calls
              to this endpoint will fail after deletion. Depending on your configured error
              behavior, agents may stop responding or continue without guardrail protection. Your
              agents in Microsoft Copilot Studio will NOT be deleted.
            </AlertDescription>
          </Alert>
          <DialogFooter>
            <Button
              variant="outline"
              disabled={pending}
              onClick={() => setDeletingEnvironment(undefined)}
            >
              Cancel
            </Button>
            <HoldToConfirm
              pending={pending}
              variant="destructive"
              onConfirm={() => {
                if (!deletingEnvironment) return
                const id = deletingEnvironment.id
                startTransition(async () => {
                  const result = await deleteCopilotStudioAction(orgSlug, workspaceSlug, id)
                  if ("error" in result) {
                    toast.error(result.error)
                    return
                  }
                  queryClient.setQueryData<typeof initialRows>(
                    options.queryKey,
                    (current) =>
                      current && {
                        ...current,
                        integrations: current.integrations.filter((item) => item.id !== id),
                      }
                  )
                  queryClient.removeQueries({
                    predicate: (query) =>
                      query.meta?.externalAgentScope === `${orgSlug}/${workspaceSlug}` &&
                      query.queryKey.includes(id),
                  })
                  setDeletingEnvironment(undefined)
                  setSelectedId(undefined)
                  toast.success("Copilot Studio connection deleted")
                })
              }}
            >
              Hold to delete connection
            </HoldToConfirm>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <Dialog
        open={!!confirmation}
        onOpenChange={(open) => {
          if (!open && !pending) setConfirmation(undefined)
        }}
      >
        <DialogContent>
          <DialogHeader>
            <DialogTitle>{confirmationText.title}</DialogTitle>
            <DialogDescription>
              {confirmationText.description}{" "}
              {confirmation?.operation === "delete" &&
              confirmation.agent.kind === "microsoft-copilot-studio"
                ? "The next tool call can rediscover this agent with the connection's policies. Deleted history and agent-specific settings will not be restored. Disconnect instead to stop callbacks. "
                : null}
              Requests already running may finish.
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" disabled={pending} onClick={() => setConfirmation(undefined)}>
              Cancel
            </Button>
            {confirmation?.operation === "delete" ? (
              <HoldToConfirm pending={pending} variant="destructive" onConfirm={confirmChange}>
                Hold to delete agent
              </HoldToConfirm>
            ) : (
              <LoadingButton
                pending={pending}
                variant={confirmation?.operation === "reconnect" ? "default" : "destructive"}
                onClick={confirmChange}
              >
                {confirmationText.label}
              </LoadingButton>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}

const skeletonColumns: ColumnDef<AdminTableFeatures, ExternalAgentRow>[] = [
  { id: "name", header: "Agent" },
  { id: "user", header: "User" },
  { id: "status", header: "Status" },
  { id: "access", header: "Approved access" },
  { id: "created", header: "Added" },
  { id: "actions", header: () => <span className="sr-only">Actions</span> },
]

export function ExternalAgentsTableSkeleton() {
  "use no memo"

  const table = useTable({ columns: skeletonColumns, data: [], features: adminTableFeatures })
  return (
    <AdminDataGrid
      ariaLabel="External agents"
      emptyState={null}
      layout={layout}
      loading
      loadingRows={6}
      rows={[]}
      table={table}
    />
  )
}

function ExternalAgentStatus({ agent }: { agent: ExternalAgent }) {
  let state: keyof typeof statuses.externalAgent = "awaitingLogin"
  if (agent.previouslyConnected || agent.kind === "microsoft-copilot-studio") state = "disconnected"
  if (agent.connected) state = "connected"
  if (agent.kind === "microsoft-copilot-studio" && !agent.disabled && !agent.environmentEnabled)
    state = "paused"
  return <Status {...statuses.externalAgent[state]} />
}

function ExternalAgentActions({ agent, pending, onRename, onChange }: ExternalAgentActionsProps) {
  if (!agent.canModify && !agent.canDisconnect && !agent.canDelete) return null
  const disconnectable =
    agent.kind === "microsoft-copilot-studio" ? !agent.disabled : agent.connected
  return (
    <div
      onClick={(event) => event.stopPropagation()}
      onKeyDown={(event) => event.stopPropagation()}
    >
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            variant="ghost"
            size="icon"
            disabled={pending}
            aria-label={`Actions for ${agent.name}`}
          >
            <MoreHorizontal aria-hidden />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuGroup>
            {agent.canModify ? (
              <DropdownMenuItem onSelect={() => onRename(agent)}>
                <Pencil aria-hidden />
                Rename
              </DropdownMenuItem>
            ) : null}
            {agent.canDisconnect && disconnectable ? (
              <DropdownMenuItem onSelect={() => onChange(agent, "disconnect")}>
                <Unplug aria-hidden />
                Disconnect
              </DropdownMenuItem>
            ) : null}
            {agent.kind === "microsoft-copilot-studio" && agent.disabled && agent.canModify ? (
              <DropdownMenuItem onSelect={() => onChange(agent, "reconnect")}>
                <RefreshCw aria-hidden />
                Reconnect
              </DropdownMenuItem>
            ) : null}
            {agent.canDelete ? (
              <DropdownMenuItem variant="destructive" onSelect={() => onChange(agent, "delete")}>
                <Trash2 aria-hidden />
                Delete agent
              </DropdownMenuItem>
            ) : null}
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}

const studioAgentLayout = {
  name: { minWidth: 180, width: 260, contentMaxWidth: 260 },
  agentId: { minWidth: 200, width: 240, contentMaxWidth: 240, hiddenBelow: "@4xl" },
  status: { minWidth: 120, width: 140 },
  lastActive: { minWidth: 130, width: 150 },
  created: { minWidth: 130, width: 150, hiddenBelow: "@5xl" },
  actions: { minWidth: 64, width: 64, align: "end" },
} satisfies Record<string, AdminColumnLayout>

function CopilotStudioAgents({
  environment,
  orgSlug,
  workspaceSlug,
  workspaceId,
  actions,
  onActivate,
}: {
  environment: CopilotStudioEnvironment
  orgSlug: string
  workspaceSlug: string
  workspaceId: string
  actions: Omit<ExternalAgentActionsProps, "agent">
  onActivate: (id: string) => void
}) {
  "use no memo"

  const [pageTokens, setPageTokens] = useState([""])
  const pageToken = pageTokens.at(-1) ?? ""
  const query = useQuery(
    queryOptions({
      queryKey: [
        "copilotStudioAgents",
        orgSlug,
        workspaceSlug,
        workspaceId,
        environment.id,
        pageToken,
      ],
      meta: { externalAgentScope: `${orgSlug}/${workspaceSlug}` },
      queryFn: async ({ signal }) => {
        const { data, error } = await listCopilotStudioAgents({
          ...browserCall(workspaceId, signal),
          path: { integrationId: environment.id },
          query: { limit: 10, page_token: pageToken || undefined },
        })
        if (error) throw new Error(error.message)
        const ids = data.agents.map((agent) => agent.client_id)
        const rows = ids.length
          ? (await loadAgents(orgSlug, workspaceSlug, signal, ids)).agents
          : []
        const byClient = new Map(rows.map((agent) => [agent.clientId, agent]))
        return {
          agents: ids.flatMap((id) => byClient.get(id) ?? []),
          nextPageToken: data.next_page_token,
        }
      },
      refetchInterval: environment.enabled && environment.agentCount > 0 ? 15_000 : false,
      placeholderData: keepPreviousData,
      retry: false,
    })
  )
  const agents = query.data?.agents ?? []
  const loading = query.isLoading || query.isPlaceholderData
  const columns = useMemo<ColumnDef<AdminTableFeatures, ExternalAgent>[]>(
    () => [
      {
        id: "name",
        header: "Studio agent",
        cell: ({ row }) => (
          <div className="flex min-w-0 items-center gap-2.5">
            <Bot aria-hidden className="size-6 shrink-0 text-muted-foreground" />
            <TruncatedText className="block min-w-0 font-medium" value={row.original.name} />
          </div>
        ),
      },
      {
        id: "agentId",
        header: () => (
          <span className="inline-flex items-center gap-1.5">
            <Fingerprint aria-hidden className="size-3.5" />
            Agent ID
          </span>
        ),
        cell: ({ row }) => (
          <TruncatedText
            className="block font-mono text-xs"
            value={row.original.copilotStudioAgentId ?? "—"}
          />
        ),
      },
      {
        id: "status",
        header: "Status",
        cell: ({ row }) => <ExternalAgentStatus agent={row.original} />,
      },
      {
        id: "lastActive",
        header: () => (
          <span className="inline-flex items-center gap-1.5">
            <Activity aria-hidden className="size-3.5 text-muted-foreground" />
            Last active
          </span>
        ),
        cell: ({ row }) =>
          row.original.lastActiveAt ? (
            <RelativeDateTime value={row.original.lastActiveAt} />
          ) : (
            <span className="text-muted-foreground">—</span>
          ),
      },
      {
        id: "created",
        header: "Added",
        cell: ({ row }) => <RelativeDateTime value={row.original.createdAt} />,
      },
      {
        id: "actions",
        header: () => <span className="sr-only">Actions</span>,
        cell: ({ row }) => <ExternalAgentActions agent={row.original} {...actions} />,
      },
    ],
    [actions]
  )
  const table = useTable({
    columns,
    data: agents,
    getRowId: (agent) => agent.clientId,
    features: adminTableFeatures,
  })
  if (query.error)
    return (
      <RequestError
        title="Agents unavailable"
        description={query.error.message}
        onRetry={async () => {
          await query.refetch()
        }}
      />
    )
  return (
    <div
      id={`copilot-studio-agents-${environment.id}`}
      className="min-w-0 bg-background [contain:inline-size]"
    >
      <AdminDataGrid
        ariaLabel={`${environment.name} agents`}
        rows={agents}
        table={table}
        layout={studioAgentLayout}
        className="gap-0"
        tableClassName="w-full table-fixed"
        loading={loading}
        loadingRows={Math.max(
          1,
          Math.min(10, environment.agentCount - (pageTokens.length - 1) * 10)
        )}
        onRowActivate={(agent) => onActivate(agent.clientId)}
        rowAriaLabel={(agent) => `Open ${agent.name}`}
        emptyState={
          <AdministrationState
            kind="empty"
            title="No Studio agents yet"
            description="Agents appear after their first tool call."
          />
        }
        pagination={
          environment.agentCount > 0 || pageTokens.length > 1 ? (
            <div className="flex items-center justify-between gap-3 px-4 py-2">
              {loading ? (
                <Skeleton className="h-4 w-24" />
              ) : (
                <span className="text-xs text-muted-foreground tabular-nums">
                  Page {pageTokens.length} · {agents.length}{" "}
                  {agents.length === 1 ? "agent" : "agents"}
                </span>
              )}
              <TablePagination
                canGoPrevious={pageTokens.length > 1}
                canGoNext={Boolean(query.data?.nextPageToken)}
                goPrevious={() => setPageTokens((tokens) => tokens.slice(0, -1))}
                goNext={() => {
                  const next = query.data?.nextPageToken
                  if (next) setPageTokens((tokens) => [...tokens, next])
                }}
                pending={query.isFetching}
              />
            </div>
          ) : null
        }
      />
    </div>
  )
}
