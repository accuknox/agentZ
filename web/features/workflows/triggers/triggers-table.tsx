"use client"

import { ConfirmDeleteDialog } from "@/components/confirm-delete-dialog"
import { useUnsupported } from "@/components/cluster-features"
import { LoadingButton } from "@/components/interior/loading-button"
import * as React from "react"
import type { Route } from "next"
import { toast } from "sonner"
import { useRouter } from "@bprogress/next/app"
import { type ColumnDef, type SortingState, useTable } from "@tanstack/react-table"
import {
  CircleAlert,
  CirclePause,
  CirclePlay,
  MoreHorizontal,
  Pencil,
  Play,
  Trash2,
} from "lucide-react"
import type {
  SortOrderQuery,
  WorkflowSchedule,
  WorkflowScheduleSortByQuery,
} from "@/lib/gateway/client"
import { TokenTablePagination } from "@/components/table-pagination"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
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
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { RelativeDateTime } from "@/components/ui/table"
import { Status, statuses } from "@/components/status"
import { describeTiming } from "@/lib/cron"
import { cn } from "@/lib/utils"
import type {
  TriggerWorkflowRunActionState,
  triggerWorkflowRunAction,
} from "@/features/workflows/runs/actions"
import type {
  deleteWorkflowScheduleFormAction,
  suspendWorkflowScheduleAction,
  updateWorkflowScheduleFormAction,
} from "@/features/workflows/triggers/actions"
import type { ScopedAction } from "./schedule-sheet"
import dynamic from "next/dynamic"
import { ScheduleSheetSkeleton } from "./schedule-sheet-skeleton"
import { useServerSorting } from "@/lib/use-token-pagination"
import { workflowPath } from "@/lib/workflow-routes"
const ScheduleSheet = dynamic(() => import("./schedule-sheet").then((m) => m.ScheduleSheet))

// Narrow tables fold the hidden columns into the name cell.
const layout = {
  name: { minWidth: 192, contentMaxWidth: 288 },
  schedule: { minWidth: 192, contentMaxWidth: 272, hiddenBelow: "@2xl", fold: true, lines: 2 },
  next_run_at: { minWidth: 112, width: 128, hiddenBelow: "@2xl" },
  created_at: { minWidth: 112, width: 128, hiddenBelow: "@2xl" },
  actions: { minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

/** The schedule row actions, bound to the workspace. */
type ScheduleActions = {
  deleteWorkflowScheduleAction: ScopedAction<typeof deleteWorkflowScheduleFormAction>
  workspaceId: string
  suspendWorkflowScheduleAction: ScopedAction<typeof suspendWorkflowScheduleAction>
  triggerWorkflowRunAction: ScopedAction<typeof triggerWorkflowRunAction>
  updateWorkflowScheduleAction: ScopedAction<typeof updateWorkflowScheduleFormAction>
}

export function ScheduleTriggersTable({
  actions,
  agentName,
  basePath,
  workflowSchedules,
  nextPageToken,
  sortBy,
  sortOrder,
}: {
  actions: ScheduleActions
  agentName: string
  basePath: string
  workflowSchedules: WorkflowSchedule[]
  nextPageToken: string
  sortBy: WorkflowScheduleSortByQuery
  sortOrder: SortOrderQuery
}) {
  "use no memo"

  const sorting: SortingState = [{ id: sortBy, desc: sortOrder === "desc" }]
  const { onSortingChange } = useServerSorting({
    fields: {
      name: "name",
      schedule: "schedule",
      created_at: "created_at",
    } satisfies Record<string, WorkflowScheduleSortByQuery>,
    pageTokenKey: "page_token",
    sorting,
    tokenStackKey: "token_stack",
  })

  const [schedules, showSuspended] = React.useOptimistic(
    workflowSchedules,
    (rows, { name, suspend }: { name: string; suspend: boolean }) =>
      rows.map((row) =>
        // A cluster that cannot be reached keeps running the schedule.
        row.name === name && !row.observed_at
          ? { ...row, suspend, next_run_at: suspend ? undefined : row.next_run_at }
          : row
      )
  )
  const toggleSuspend = React.useCallback(
    (schedule: WorkflowSchedule) =>
      React.startTransition(async () => {
        const suspend = !schedule.suspend
        showSuspended({ name: schedule.name, suspend })
        const failure = suspend ? "Could not pause schedule" : "Could not resume schedule"
        try {
          const { error, pending } = await actions.suspendWorkflowScheduleAction(
            agentName,
            schedule,
            suspend
          )
          if (error) toast.error(failure, { description: error.message })
          else if (suspend && pending)
            toast.info("Pause saved", {
              description: `${schedule.name} can start runs until its cluster applies the pause.`,
            })
        } catch {
          toast.error(failure, { description: "Check your connection and try again." })
        }
      }),
    [actions, agentName, showSuspended]
  )

  const columns = React.useMemo<ColumnDef<AdminTableFeatures, WorkflowSchedule>[]>(
    () => [
      {
        accessorKey: "name",
        enableSorting: true,
        header: "Name",
        cell: ({ row: { original } }) => (
          <span className="flex min-w-0 flex-col">
            <span className="flex min-w-0 items-center gap-2">
              <span className="truncate font-medium">{original.name}</span>
              <ScheduleStatus {...original} />
            </span>
            {original.observed_at ? (
              <span className="truncate text-xs text-muted-foreground">
                Offline, seen <RelativeDateTime value={original.observed_at} />
              </span>
            ) : null}
            <span
              className={cn("truncate text-xs text-muted-foreground", whileHidden(layout.schedule))}
            >
              {describeTiming(original)}
              {original.next_run_at ? (
                <>
                  {" · "}
                  <RelativeDateTime value={original.next_run_at} />
                </>
              ) : null}
            </span>
          </span>
        ),
      },
      {
        accessorKey: "schedule",
        enableSorting: true,
        header: "Schedule",
        cell: ({ row }) => <ScheduleDescription {...row.original} />,
      },
      {
        accessorKey: "next_run_at",
        header: "Next run",
        cell: ({ row }) =>
          row.original.next_run_at ? (
            <RelativeDateTime value={row.original.next_run_at} className="text-foreground" />
          ) : (
            <span className="text-muted-foreground">—</span>
          ),
      },
      {
        accessorKey: "created_at",
        enableSorting: true,
        header: "Age",
        cell: ({ row }) => <RelativeDateTime value={row.original.created_at} />,
      },
      {
        id: "actions",
        cell: ({ row }) => (
          <ScheduleRowActions
            actions={actions}
            agentName={agentName}
            item={row.original}
            toggleSuspend={toggleSuspend}
          />
        ),
      },
    ],
    [actions, agentName, toggleSuspend]
  )

  const table = useTable({
    data: schedules,
    columns,
    features: adminTableFeatures,
    manualSorting: true,
    onSortingChange,
    state: { sorting },
  })

  return (
    <AdminDataGrid
      ariaLabel="Workflow schedules"
      emptyState={
        <AdministrationState
          kind="empty"
          title="No schedules"
          description="Schedules start runs on a cron. Create one with New schedule."
        />
      }
      layout={layout}
      pagination={<TokenTablePagination nextPageToken={nextPageToken} />}
      rowHref={(schedule) =>
        `${workflowPath(basePath, agentName, schedule.workflow_name)}/runs?trigger_type=Schedule&schedule_name=${encodeURIComponent(schedule.name)}` as Route
      }
      rows={schedules}
      table={table}
    />
  )
}

const skeletonColumns: ColumnDef<AdminTableFeatures, WorkflowSchedule>[] = [
  { id: "name", header: "Name", enableSorting: true },
  { id: "schedule", header: "Schedule", enableSorting: true },
  { id: "next_run_at", header: "Next run" },
  { id: "created_at", header: "Age", enableSorting: true },
  { id: "actions" },
]

export function ScheduleTriggersTableSkeleton() {
  "use no memo"

  const table = useTable({
    data: [],
    columns: skeletonColumns,
    features: adminTableFeatures,
  })
  return (
    <AdminDataGrid
      ariaLabel="Workflow schedules"
      emptyState={null}
      layout={layout}
      loading
      loadingRows={6}
      rows={[]}
      table={table}
    />
  )
}

function ScheduleStatus({ pending_change, suspend }: WorkflowSchedule) {
  if (!pending_change && !suspend) return null
  return (
    <Status
      {...statuses.schedule[pending_change?.action ?? "paused"]}
      className="font-normal text-muted-foreground"
    />
  )
}

function ScheduleDescription({ schedule, run_at, time_zone, suspend }: WorkflowSchedule) {
  const description = describeTiming({ schedule, run_at, time_zone })
  if (!schedule) return <span className="truncate">{description}</span>
  if (description === schedule) return <span className="font-mono text-sm">{schedule}</span>
  return (
    <span className={cn("flex min-w-0 flex-col", suspend && "text-muted-foreground")}>
      <span className="truncate">{description}</span>
      <span className="truncate font-mono text-xs text-muted-foreground">{schedule}</span>
    </span>
  )
}

function ScheduleRowActions({
  actions,
  agentName,
  item,
  toggleSuspend,
}: {
  actions: ScheduleActions
  agentName: string
  item: WorkflowSchedule
  toggleSuspend: (schedule: WorkflowSchedule) => void
}) {
  const [editOpen, setEditOpen] = React.useState(false)
  const [runOpen, setRunOpen] = React.useState(false)
  const [deleteOpen, setDeleteOpen] = React.useState(false)
  const pending = item.pending_change?.action
  const offline = item.observed_at !== undefined
  const editable = !offline && !pending
  const runUnsupported = useUnsupported("Workflows")

  return (
    <div
      className="flex justify-end"
      onClick={(event) => event.stopPropagation()}
      onKeyDown={(event) => event.stopPropagation()}
    >
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="ghost" size="icon" className="size-8">
            <span className="sr-only">Open menu</span>
            <MoreHorizontal />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuItem
            disabled={!editable || runUnsupported !== undefined}
            onSelect={() => setRunOpen(true)}
          >
            <Play />
            Run
          </DropdownMenuItem>
          <DropdownMenuItem disabled={!editable} onSelect={() => setEditOpen(true)}>
            <Pencil />
            Edit
          </DropdownMenuItem>
          <DropdownMenuItem
            disabled={item.suspend ? !editable : pending !== undefined && pending !== "edit"}
            onSelect={() => toggleSuspend(item)}
          >
            {item.suspend ? <CirclePlay /> : <CirclePause />}
            {item.suspend ? "Resume" : "Pause"}
          </DropdownMenuItem>
          <DropdownMenuItem
            variant="destructive"
            disabled={pending === "delete"}
            onSelect={() => setDeleteOpen(true)}
          >
            <Trash2 />
            Delete
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      {editOpen && (
        <React.Suspense fallback={<ScheduleSheetSkeleton editing onOpenChange={setEditOpen} />}>
          <ScheduleSheet
            agentName={agentName}
            workflowName={item.workflow_name}
            scheduleItem={item}
            saveWorkflowScheduleAction={actions.updateWorkflowScheduleAction}
            workspaceId={actions.workspaceId}
            onOpenChangeAction={setEditOpen}
          />
        </React.Suspense>
      )}
      <RunScheduleDialog
        agentName={agentName}
        item={item}
        open={runOpen}
        setOpen={setRunOpen}
        triggerWorkflowRunAction={actions.triggerWorkflowRunAction}
      />
      <ConfirmDeleteDialog
        open={deleteOpen}
        onOpenChange={setDeleteOpen}
        title={`Delete ${item.name}?`}
        description={
          offline
            ? "This schedule's cluster is offline. The schedule and every run it started are deleted only when the cluster confirms it. Until then the schedule can start runs. You cannot undo this action."
            : "Deleting this Workflow schedule also deletes every run it started, including their results and history. You cannot undo this action."
        }
        action={actions.deleteWorkflowScheduleAction.bind(null, agentName)}
        success={offline ? "Deletion saved" : "Schedule deleted"}
        fields={{ name: item.name, workflow_name: item.workflow_name }}
      />
    </div>
  )
}

function RunScheduleDialog({
  agentName,
  item,
  open,
  setOpen,
  triggerWorkflowRunAction,
}: {
  agentName: string
  item: WorkflowSchedule
  open: boolean
  setOpen: React.Dispatch<React.SetStateAction<boolean>>
  triggerWorkflowRunAction: ScheduleActions["triggerWorkflowRunAction"]
}) {
  const router = useRouter()
  const [state, action, pending] = React.useActionState(
    async (state: TriggerWorkflowRunActionState, formData: FormData) => {
      const result = await triggerWorkflowRunAction(
        agentName,
        item.workflow_name,
        item.name,
        state,
        formData
      )
      if (result.href) {
        toast.success("Workflow started")
        router.push(result.href)
      }
      return result
    },
    { success: false }
  )

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Run {item.name} now?</DialogTitle>
          <DialogDescription>
            Start a run now with the saved schedule configuration.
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
          <form action={action}>
            <input type="hidden" name="workflow_name" value={item.workflow_name} />
            <input type="hidden" name="schedule_name" value={item.name} />
            <LoadingButton pending={pending} type="submit">
              <Play />
              Run
            </LoadingButton>
          </form>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
