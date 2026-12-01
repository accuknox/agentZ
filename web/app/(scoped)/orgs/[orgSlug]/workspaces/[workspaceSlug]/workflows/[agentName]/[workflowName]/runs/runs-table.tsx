"use client"

import { HoldToConfirm } from "@/components/interior/hold-to-confirm"

import * as React from "react"
import { toast } from "sonner"
import type { Route } from "next"
import Link from "next/link"
import { useRouter } from "@bprogress/next/app"
import { getCoreRowModel, type ColumnDef, useReactTable } from "@tanstack/react-table"
import {
  experimental_streamedQuery as streamedQuery,
  queryOptions,
  useQuery,
} from "@tanstack/react-query"
import {
  ArrowUp,
  CalendarSync,
  CircleAlert,
  FlaskConical,
  MessageCircle,
  MoreHorizontal,
  Play,
  Trash2,
  Webhook,
  type LucideIcon,
} from "lucide-react"
import { RunElapsed } from "@/components/blocks/workflow/run-elapsed"
import {
  getWorkflowRun,
  watchWorkflowRuns,
  type ListWorkflowRunsData,
  type WatchWorkflowRunsResponse,
  type WorkflowRunSummary,
  type WorkflowRunTriggerType,
} from "@/lib/gateway/client"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { follow } from "@/lib/stream"
import { workflowRunPath } from "@/lib/workflow-routes"
import { TokenTablePagination } from "@/components/table-pagination"
import { AdminDataGrid, type AdminColumnLayout } from "@/components/admin-data-grid"
import { useTokenPagination } from "@/lib/use-token-pagination"
import { Status, statuses } from "@/components/status"
import { AlertDescription, Alert } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Spinner } from "@/components/ui/spinner"
import { RelativeDateTime } from "@/components/ui/table"
import type { DeleteWorkflowRunActionState } from "@/data/workflow-run.actions"

export type RunFilters = Pick<
  NonNullable<ListWorkflowRunsData["query"]>,
  "status" | "trigger_type" | "schedule_name" | "webhook_api_key_id"
>

export const triggerIcons = {
  Schedule: CalendarSync,
  Webhook: Webhook,
  Evaluation: FlaskConical,
  Manual: Play,
} satisfies Record<WorkflowRunTriggerType, LucideIcon>

type DeleteAction = (
  agentName: string,
  workflowName: string,
  state: DeleteWorkflowRunActionState,
  formData: FormData
) => Promise<DeleteWorkflowRunActionState>

const layout: Record<string, AdminColumnLayout> = {
  name: { minWidth: 224, contentMaxWidth: 320 },
  status: { minWidth: 144, width: 144 },
  trigger: { minWidth: 176, contentMaxWidth: 240 },
  started: { minWidth: 128, width: 128 },
  duration: { minWidth: 112, width: 112, align: "end" },
  stages: { minWidth: 112, width: 112, align: "end", hiddenBelow: "md" },
  actions: { minWidth: 64, width: 64 },
}

const newestFirst = (a: WorkflowRunSummary, b: WorkflowRunSummary) =>
  Date.parse(b.created_at) - Date.parse(a.created_at) || a.name.localeCompare(b.name)

/** Lists runs; the first page also inserts new matching runs, up to pageSize, while the stream is open. */
export function RunsTable({
  workspacePath,
  agentName,
  workflowName,
  workspaceId,
  filters,
  live,
  webhookKeys,
  workflowRuns,
  pageSize,
  hasNextPage,
  nextPageToken,
  deleteWorkflowRunAction,
}: {
  workspacePath: string
  agentName: string
  workflowName: string
  workspaceId: string
  filters: RunFilters
  live: boolean
  webhookKeys: Record<string, string>
  workflowRuns: WorkflowRunSummary[]
  pageSize: number
  hasNextPage: boolean
  nextPageToken: string
  deleteWorkflowRunAction: DeleteAction
}) {
  "use no memo"
  const oldest = workflowRuns.at(-1)?.created_at
  const belongsHere = (run: WorkflowRunSummary) =>
    (!filters.status || run.status === filters.status) &&
    (!filters.trigger_type || run.trigger_type === filters.trigger_type) &&
    (!filters.schedule_name || run.schedule_name === filters.schedule_name) &&
    (!filters.webhook_api_key_id || run.webhook_api_key_id === filters.webhook_api_key_id) &&
    (!hasNextPage || !oldest || Date.parse(run.created_at) > Date.parse(oldest))

  const query = useQuery(
    queryOptions({
      enabled: live || workflowRuns.length > 0,
      placeholderData: workflowRuns,
      queryFn: streamedQuery<
        WatchWorkflowRunsResponse,
        WorkflowRunSummary[],
        readonly ["watchWorkflowRuns", string, string, string, boolean, string[]]
      >({
        initialValue: workflowRuns,
        reducer: (rows, event) => {
          const byName = new Map(rows.map((row) => [row.name, row]))
          for (const run of event.workflow_runs) {
            if (byName.has(run.name) || (live && belongsHere(run))) byName.set(run.name, run)
          }
          return [...byName.values()].sort(newestFirst).slice(0, pageSize)
        },
        refetchMode: "reset",
        streamFn: ({ signal }) =>
          follow(signal, async () => {
            const result = await watchWorkflowRuns({
              baseUrl: await getGatewayBaseURL(),
              // Without names the gateway streams the newest runs, including ones created later.
              body: live ? {} : { run_names: workflowRuns.map((run) => run.name) },
              headers: { "X-AgentZ-Workspace-ID": workspaceId },
              path: { agentName, workflowName },
              signal,
              sseMaxRetryAttempts: 1,
            })
            return result.stream
          }),
      }),
      queryKey: [
        "watchWorkflowRuns",
        workspaceId,
        agentName,
        workflowName,
        live,
        workflowRuns.map((run) => run.name),
      ],
      refetchOnMount: "always",
      refetchOnReconnect: "always",
      refetchOnWindowFocus: false,
      staleTime: Infinity,
    })
  )
  const rows = query.data ?? workflowRuns
  // While the pointer is over the list, arrivals wait so rows never move under it.
  const [held, setHeld] = React.useState<ReadonlySet<string>>()
  const visible = held ? rows.filter((run) => held.has(run.name)) : rows
  const waiting = rows.length - visible.length

  const { canGoPrevious, goPrevious } = useTokenPagination({
    pageTokenKey: "page_token",
    tokenStackKey: "token_stack",
  })
  const columns = React.useMemo<ColumnDef<WorkflowRunSummary>[]>(
    () => [
      {
        id: "name",
        header: "Run",
        cell: ({ row }) => <span className="font-medium">{row.original.name}</span>,
      },
      {
        id: "status",
        header: "Status",
        cell: ({ row }) => (
          <Status {...statuses.run[row.original.status]} message={row.original.message} />
        ),
      },
      {
        id: "trigger",
        header: "Trigger",
        cell: ({ row }) => {
          const { trigger_type, schedule_name, webhook_api_key_id } = row.original
          const Icon = triggerIcons[trigger_type]
          return (
            <span className="flex min-w-0 items-center gap-2">
              <Icon aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />
              <span className="truncate">
                {schedule_name ??
                  (webhook_api_key_id && webhookKeys[webhook_api_key_id]) ??
                  trigger_type}
              </span>
            </span>
          )
        },
      },
      {
        id: "started",
        header: "Started",
        cell: ({ row }) => (
          <RelativeDateTime value={row.original.started_at ?? row.original.created_at} />
        ),
      },
      {
        id: "duration",
        header: "Duration",
        cell: ({ row }) => <RunElapsed key={row.original.name} {...row.original} />,
      },
      {
        id: "stages",
        header: "Stages",
        cell: ({ row }) => {
          const { total, succeeded, failed } = row.original.step_counts
          if (!total) return <span className="text-muted-foreground">—</span>
          return (
            <span className="tabular-nums">
              {succeeded}/{total}
              {failed ? <span className="ml-1.5 text-destructive">{failed} failed</span> : null}
            </span>
          )
        },
      },
      {
        id: "actions",
        cell: ({ row }) => (
          <RunActions
            workspacePath={workspacePath}
            agentName={agentName}
            workflowName={workflowName}
            workspaceId={workspaceId}
            run={row.original}
            deleteWorkflowRunAction={deleteWorkflowRunAction}
            leavesPageEmpty={visible.length === 1 && canGoPrevious}
            goPrevious={goPrevious}
          />
        ),
      },
    ],
    [
      agentName,
      canGoPrevious,
      workspacePath,
      deleteWorkflowRunAction,
      goPrevious,
      visible.length,
      webhookKeys,
      workflowName,
      workspaceId,
    ]
  )

  // eslint-disable-next-line react-hooks/incompatible-library -- TanStack Table is not React Compiler compatible yet.
  const table = useReactTable({
    data: visible,
    columns,
    getCoreRowModel: getCoreRowModel(),
    manualPagination: true,
  })

  return (
    <div
      className="relative"
      onPointerEnter={() => setHeld(new Set(rows.map((run) => run.name)))}
      onPointerLeave={() => setHeld(undefined)}
    >
      {waiting ? (
        <Button
          size="sm"
          variant="secondary"
          className="absolute top-1.5 left-1/2 z-10 -translate-x-1/2 rounded-full shadow-sm"
          onClick={() => setHeld(new Set(rows.map((run) => run.name)))}
        >
          <ArrowUp data-icon="inline-start" />
          {waiting === 1 ? "1 new run" : `${waiting} new runs`}
        </Button>
      ) : null}
      <AdminDataGrid
        ariaLabel="Workflow runs"
        emptyState={
          <p className="py-8 text-center text-muted-foreground">
            {Object.values(filters).some(Boolean) ? "No runs match these filters." : "No runs yet."}
          </p>
        }
        layout={layout}
        pagination={
          <TokenTablePagination hasNextPage={hasNextPage} nextPageToken={nextPageToken} />
        }
        rowHref={(run) => workflowRunPath(workspacePath, agentName, workflowName, run.name)}
        rows={visible}
        table={table}
      />
    </div>
  )
}

function RunActions({
  workspacePath,
  agentName,
  workflowName,
  workspaceId,
  run,
  deleteWorkflowRunAction,
  leavesPageEmpty,
  goPrevious,
}: {
  workspacePath: string
  agentName: string
  workflowName: string
  workspaceId: string
  run: WorkflowRunSummary
  deleteWorkflowRunAction: DeleteAction
  leavesPageEmpty: boolean
  goPrevious: () => void
}) {
  const [deleteOpen, setDeleteOpen] = React.useState(false)
  const [menuOpen, setMenuOpen] = React.useState(false)
  const detail = useQuery(
    queryOptions({
      enabled: menuOpen,
      queryKey: ["workflowRun", workspaceId, agentName, workflowName, run.name],
      queryFn: async () => {
        const result = await getWorkflowRun({
          baseUrl: await getGatewayBaseURL(),
          headers: { "X-AgentZ-Workspace-ID": workspaceId },
          path: { agentName, workflowName, runName: run.name },
        })
        if (result.error) throw new Error(result.error.message)
        return result.data
      },
      retry: false,
      staleTime: 60_000,
    })
  )
  const sessionID = detail.data?.session_id

  return (
    <>
      <div
        className="flex justify-end"
        onClick={(event) => event.stopPropagation()}
        onKeyDown={(event) => event.stopPropagation()}
      >
        <DropdownMenu open={menuOpen} onOpenChange={setMenuOpen}>
          <DropdownMenuTrigger asChild>
            <Button variant="ghost" size="icon" className="size-8">
              <span className="sr-only">Open menu</span>
              <MoreHorizontal />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuGroup>
              {sessionID ? (
                <DropdownMenuItem asChild>
                  <Link
                    href={
                      `${workspacePath}/agents/${encodeURIComponent(agentName)}/sessions/${encodeURIComponent(sessionID)}` as Route
                    }
                  >
                    <MessageCircle />
                    Open session
                  </Link>
                </DropdownMenuItem>
              ) : (
                <DropdownMenuItem disabled>
                  {detail.isFetching ? <Spinner /> : <MessageCircle />}
                  Open session
                </DropdownMenuItem>
              )}
              <DropdownMenuItem
                variant="destructive"
                onSelect={(event) => {
                  event.preventDefault()
                  setDeleteOpen(true)
                }}
              >
                <Trash2 />
                Delete
              </DropdownMenuItem>
            </DropdownMenuGroup>
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
      <DeleteRunDialog
        agentName={agentName}
        workflowName={workflowName}
        run={run}
        deleteWorkflowRunAction={deleteWorkflowRunAction}
        leavesPageEmpty={leavesPageEmpty}
        goPrevious={goPrevious}
        open={deleteOpen}
        setOpen={setDeleteOpen}
      />
    </>
  )
}

function DeleteRunDialog({
  agentName,
  workflowName,
  run,
  deleteWorkflowRunAction,
  leavesPageEmpty,
  goPrevious,
  open,
  setOpen,
}: {
  agentName: string
  workflowName: string
  run: WorkflowRunSummary
  deleteWorkflowRunAction: DeleteAction
  leavesPageEmpty: boolean
  goPrevious: () => void
  open: boolean
  setOpen: (open: boolean) => void
}) {
  const router = useRouter()
  const [state, formAction, pending] = React.useActionState(
    deleteWorkflowRunAction.bind(null, agentName, workflowName),
    { success: false, error: undefined }
  )

  React.useEffect(() => {
    if (pending || !state.success) return
    toast.success("Workflow run deleted")
    setOpen(false)
    if (leavesPageEmpty) goPrevious()
    else router.refresh()
  }, [goPrevious, leavesPageEmpty, pending, router, setOpen, state.success])

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Delete {run.name}?</DialogTitle>
          <DialogDescription>
            Deleting this Workflow run removes it permanently. You cannot undo this action.
          </DialogDescription>
        </DialogHeader>
        {state.error ? (
          <Alert variant="destructive">
            <CircleAlert aria-hidden="true" />
            <AlertDescription>{state.error.message}</AlertDescription>
          </Alert>
        ) : null}
        <DialogFooter>
          <DialogClose asChild>
            <Button type="button" variant="outline" disabled={pending}>
              Cancel
            </Button>
          </DialogClose>
          <form action={formAction}>
            <input type="hidden" name="run_name" value={run.name} />
            <HoldToConfirm pending={pending} type="submit" variant="destructive">
              <Trash2 />
              Hold to delete
            </HoldToConfirm>
          </form>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
