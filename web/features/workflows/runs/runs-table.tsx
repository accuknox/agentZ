"use client"

import * as React from "react"
import { toast } from "sonner"
import type { Route } from "next"
import Link from "next/link"
import { useRouter } from "@bprogress/next/app"
import { type ColumnDef, useTable } from "@tanstack/react-table"
import { queryOptions, useQuery } from "@tanstack/react-query"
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
import { RunElapsed } from "@/features/workflows/run-elapsed"
import { HoldToConfirm } from "@/components/interior/hold-to-confirm"
import {
  getWorkflowRun,
  type ListWorkflowRunsData,
  type WorkflowRunSummary,
  type WorkflowRunTriggerType,
} from "@/lib/gateway/client"
import { browserCall } from "@/lib/gateway/call"
import { currentRuns, useSeenRuns } from "./runs"
import { workflowRunPath } from "@/lib/workflow-routes"
import { TokenTablePagination } from "@/components/table-pagination"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import { useTokenPagination } from "@/lib/use-token-pagination"
import { active, deliveryLabels } from "@/features/workflows/run-view"
import { runStatus, Status } from "@/components/status"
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
import { cn } from "@/lib/utils"
import type { FormState } from "@/data/types"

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
  state: FormState,
  formData: FormData
) => Promise<FormState>

// Narrow tables fold the hidden columns into the run cell. Status hides before it strictly
// must, so phone rows keep room for the run name.
const layout = {
  name: { minWidth: 176, contentMaxWidth: 320 },
  status: { minWidth: 128, width: 144, hiddenBelow: "@lg", fold: true },
  trigger: { minWidth: 160, contentMaxWidth: 240, hiddenBelow: "@4xl", fold: true },
  started: { minWidth: 112, width: 128, hiddenBelow: "@4xl" },
  duration: { minWidth: 96, width: 112, align: "end", hiddenBelow: "@2xl" },
  stages: { minWidth: 112, width: 112, align: "end", hiddenBelow: "@2xl" },
  actions: { minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

/** Lists runs. The first page also inserts new matching runs as they start, up to pageSize. */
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
  nextPageToken: string
  deleteWorkflowRunAction: DeleteAction
}) {
  "use no memo"
  const oldest = workflowRuns.at(-1)?.created_at
  const page = {
    matches: (run: WorkflowRunSummary) =>
      (!filters.status || run.status === filters.status) &&
      (!filters.trigger_type || run.trigger_type === filters.trigger_type) &&
      (!filters.schedule_name || run.schedule_name === filters.schedule_name) &&
      (!filters.webhook_api_key_id || run.webhook_api_key_id === filters.webhook_api_key_id),
    admits: (run: WorkflowRunSummary) =>
      live && (!nextPageToken || !oldest || Date.parse(run.created_at) > Date.parse(oldest)),
    size: pageSize,
  }

  const rows = currentRuns(workflowRuns, useSeenRuns(workspaceId, agentName, workflowName), page)
  // While the pointer is over the list, arrivals wait so rows never move under it.
  const [held, setHeld] = React.useState<ReadonlySet<string>>()
  const visible = held ? rows.filter((run) => held.has(run.name)) : rows
  const waiting = rows.length - visible.length

  const { canGoPrevious, goPrevious } = useTokenPagination({
    pageTokenKey: "page_token",
    tokenStackKey: "token_stack",
  })
  const columns = React.useMemo<ColumnDef<AdminTableFeatures, WorkflowRunSummary>[]>(() => {
    const triggerLabel = ({
      trigger_type,
      schedule_name,
      webhook_api_key_id,
    }: WorkflowRunSummary) =>
      schedule_name ?? (webhook_api_key_id && webhookKeys[webhook_api_key_id]) ?? trigger_type
    return [
      {
        id: "name",
        header: "Run",
        cell: ({ row: { original } }) => (
          <span className="flex min-w-0 flex-col">
            <span className="truncate font-medium">{original.name}</span>
            {original.stop_requested ? (
              <span className="truncate text-xs text-muted-foreground">
                {original.stop_requested === "delete" ? "Deletion pending" : "Cancellation pending"}
              </span>
            ) : null}
            {original.observed_at ? (
              <span className="truncate text-xs text-muted-foreground">
                Offline, last confirmed{" "}
                <RelativeDateTime value={original.observed_at} className="inline" />
              </span>
            ) : null}
            {!active(original) && original.delivery_status ? (
              <span className="truncate text-xs text-muted-foreground">
                {deliveryLabels[original.delivery_status]}
              </span>
            ) : null}
            <span
              className={cn(
                "flex min-w-0 items-center gap-1.5 text-xs text-muted-foreground",
                whileHidden(layout.trigger)
              )}
            >
              <span className={cn("flex shrink-0", whileHidden(layout.status))}>
                <Status {...runStatus(original)} message={original.message} />
              </span>
              <span className="truncate">{triggerLabel(original)}</span>
              <span aria-hidden="true">·</span>
              <span className="shrink-0">
                <RelativeDateTime value={original.started_at ?? original.created_at} />
              </span>
            </span>
          </span>
        ),
      },
      {
        id: "status",
        header: "Status",
        cell: ({ row }) => <Status {...runStatus(row.original)} message={row.original.message} />,
      },
      {
        id: "trigger",
        header: "Trigger",
        cell: ({ row }) => {
          const Icon = triggerIcons[row.original.trigger_type]
          return (
            <span className="flex min-w-0 items-center gap-2">
              <Icon aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />
              <span className="truncate">{triggerLabel(row.original)}</span>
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
          const { total, succeeded, skipped, failed, unacked } = row.original.stage_counts
          if (!total) return <span className="text-muted-foreground">—</span>
          return (
            <span className="tabular-nums">
              {succeeded + skipped}/{total}
              {failed ? <span className="ml-1.5 text-destructive">{failed} failed</span> : null}
              {unacked ? (
                <span className="ml-1.5 text-muted-foreground">{unacked} unacked</span>
              ) : null}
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
    ]
  }, [
    agentName,
    canGoPrevious,
    workspacePath,
    deleteWorkflowRunAction,
    goPrevious,
    visible.length,
    webhookKeys,
    workflowName,
    workspaceId,
  ])

  const table = useTable({
    data: visible,
    columns,
    features: adminTableFeatures,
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
          <AdministrationState
            kind="empty"
            title={
              Object.values(filters).some(Boolean) ? "No runs match these filters" : "No runs yet"
            }
          />
        }
        layout={layout}
        pagination={<TokenTablePagination nextPageToken={nextPageToken} />}
        rowHref={(run) => workflowRunPath(workspacePath, agentName, workflowName, run.name)}
        rows={visible}
        table={table}
      />
    </div>
  )
}

const skeletonColumns: ColumnDef<AdminTableFeatures, WorkflowRunSummary>[] = [
  { id: "name", header: "Run" },
  { id: "status", header: "Status" },
  { id: "trigger", header: "Trigger" },
  { id: "started", header: "Started" },
  { id: "duration", header: "Duration" },
  { id: "stages", header: "Stages" },
  { id: "actions" },
]

export function RunsTableSkeleton() {
  "use no memo"

  const table = useTable({ data: [], columns: skeletonColumns, features: adminTableFeatures })
  return (
    <div className="relative">
      <AdminDataGrid
        ariaLabel="Workflow runs"
        emptyState={null}
        layout={layout}
        loading
        loadingRows={8}
        rows={[]}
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
          ...browserCall(workspaceId),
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
              <DropdownMenuItem variant="destructive" onSelect={() => setDeleteOpen(true)}>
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
    async (previous: FormState, formData: FormData) => {
      const result = await deleteWorkflowRunAction(agentName, workflowName, previous, formData)
      if (!result.success) return result
      toast.success("Workflow run deleted")
      setOpen(false)
      if (leavesPageEmpty) goPrevious()
      else router.refresh()
      return result
    },
    { success: false, error: undefined }
  )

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
