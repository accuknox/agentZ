"use client"

import { HoldToConfirm } from "@/components/interior/hold-to-confirm"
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
  WorkflowSummary,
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
import { describeCron } from "@/lib/cron"
import { cn } from "@/lib/utils"
import type { DeleteWorkflowScheduleFormState } from "@/data/types"
import type {
  TriggerWorkflowRunActionState,
  triggerWorkflowRunAction,
} from "@/data/workflow-run.actions"
import type {
  deleteWorkflowScheduleFormAction,
  getWorkflowInputContractAction,
  suspendWorkflowScheduleAction,
  updateWorkflowScheduleFormAction,
} from "@/data/workflow-schedule.actions"
import { ScheduleSheet, type ScopedAction } from "./schedule-sheet"
import { useServerSorting } from "@/lib/use-token-pagination"
import { workflowPath } from "@/lib/workflow-routes"

// Narrow tables fold the hidden columns into the name cell.
const layout = {
  name: { minWidth: 192, contentMaxWidth: 288 },
  workflow_name: { minWidth: 192, contentMaxWidth: 288, hiddenBelow: "@4xl", fold: true },
  schedule: { minWidth: 192, contentMaxWidth: 272, hiddenBelow: "@2xl", fold: true },
  next_run_at: { minWidth: 112, width: 128, hiddenBelow: "@2xl" },
  created_at: { minWidth: 112, width: 128, hiddenBelow: "@2xl" },
  actions: { minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

/** The schedule row actions, bound to the workspace. */
type ScheduleActions = {
  deleteWorkflowScheduleAction: ScopedAction<typeof deleteWorkflowScheduleFormAction>
  getWorkflowInputContractAction: ScopedAction<typeof getWorkflowInputContractAction>
  suspendWorkflowScheduleAction: ScopedAction<typeof suspendWorkflowScheduleAction>
  triggerWorkflowRunAction: ScopedAction<typeof triggerWorkflowRunAction>
  updateWorkflowScheduleAction: ScopedAction<typeof updateWorkflowScheduleFormAction>
}

export function ScheduleTriggersTable({
  actions,
  agentName,
  basePath,
  workflows,
  workflowSchedules,
  hasNextPage,
  nextPageToken,
  scoped,
  sortBy,
  sortOrder,
}: {
  actions: ScheduleActions
  agentName: string
  basePath: string
  workflows: WorkflowSummary[]
  workflowSchedules: WorkflowSchedule[]
  hasNextPage: boolean
  nextPageToken: string
  /** Lists one workflow's schedules, so the workflow column is redundant. */
  scoped: boolean
  sortBy: WorkflowScheduleSortByQuery
  sortOrder: SortOrderQuery
}) {
  "use no memo"

  const sorting: SortingState = [{ id: sortBy, desc: sortOrder === "desc" }]
  const { onSortingChange } = useServerSorting({
    fields: {
      name: "name",
      workflow_name: "workflow_name",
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
        row.name === name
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
          const { error } = await actions.suspendWorkflowScheduleAction(
            agentName,
            schedule,
            suspend
          )
          if (error) toast.error(failure, { description: error.message })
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
              {original.suspend ? (
                <Status
                  {...statuses.schedule.paused}
                  className="font-normal text-muted-foreground"
                />
              ) : null}
            </span>
            <span className="truncate text-xs text-muted-foreground">
              {scoped ? null : (
                <span className={cn("font-mono", whileHidden(layout.workflow_name))}>
                  {original.workflow_name}
                </span>
              )}
              <span className={whileHidden(layout.schedule)}>
                {scoped ? null : " · "}
                {describeCron(original.schedule, original.time_zone ?? "UTC") ?? original.schedule}
                {original.next_run_at ? (
                  <>
                    {" · "}
                    <RelativeDateTime value={original.next_run_at} />
                  </>
                ) : null}
              </span>
            </span>
          </span>
        ),
      },
      {
        accessorKey: "workflow_name",
        enableSorting: true,
        header: "Workflow",
        cell: ({ row }) => <span className="font-mono text-sm">{row.original.workflow_name}</span>,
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
            workflows={workflows}
            item={row.original}
            toggleSuspend={toggleSuspend}
          />
        ),
      },
    ],
    [actions, agentName, scoped, toggleSuspend, workflows]
  )

  const table = useTable({
    data: schedules,
    columns,
    features: adminTableFeatures,
    manualSorting: true,
    onSortingChange,
    state: { sorting, columnVisibility: { workflow_name: !scoped } },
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
      pagination={<TokenTablePagination hasNextPage={hasNextPage} nextPageToken={nextPageToken} />}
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
  { id: "workflow_name", header: "Workflow", enableSorting: true },
  { id: "schedule", header: "Schedule", enableSorting: true },
  { id: "next_run_at", header: "Next run" },
  { id: "created_at", header: "Age", enableSorting: true },
  { id: "actions" },
]

export function ScheduleTriggersTableSkeleton({ scoped }: { scoped: boolean }) {
  "use no memo"

  const table = useTable({
    data: [],
    columns: skeletonColumns,
    features: adminTableFeatures,
    state: { columnVisibility: { workflow_name: !scoped } },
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

function ScheduleDescription({ schedule, time_zone, suspend }: WorkflowSchedule) {
  const description = describeCron(schedule, time_zone ?? "UTC")
  if (!description) return <span className="font-mono text-sm">{schedule}</span>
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
  workflows,
  item,
  toggleSuspend,
}: {
  actions: ScheduleActions
  agentName: string
  workflows: WorkflowSummary[]
  item: WorkflowSchedule
  toggleSuspend: (schedule: WorkflowSchedule) => void
}) {
  const [editOpen, setEditOpen] = React.useState(false)
  const [runOpen, setRunOpen] = React.useState(false)
  const [deleteOpen, setDeleteOpen] = React.useState(false)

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
            onSelect={(event) => {
              event.preventDefault()
              setRunOpen(true)
            }}
          >
            <Play />
            Run
          </DropdownMenuItem>
          <DropdownMenuItem
            onSelect={(event) => {
              event.preventDefault()
              setEditOpen(true)
            }}
          >
            <Pencil />
            Edit
          </DropdownMenuItem>
          <DropdownMenuItem onSelect={() => toggleSuspend(item)}>
            {item.suspend ? <CirclePlay /> : <CirclePause />}
            {item.suspend ? "Resume" : "Pause"}
          </DropdownMenuItem>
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
        </DropdownMenuContent>
      </DropdownMenu>
      <ScheduleSheet
        agentName={agentName}
        workflows={workflows}
        scheduleItem={item}
        saveWorkflowScheduleAction={actions.updateWorkflowScheduleAction}
        getWorkflowInputContractAction={actions.getWorkflowInputContractAction}
        open={editOpen}
        onOpenChangeAction={setEditOpen}
      />
      <RunScheduleDialog
        agentName={agentName}
        item={item}
        open={runOpen}
        setOpen={setRunOpen}
        triggerWorkflowRunAction={actions.triggerWorkflowRunAction}
      />
      <DeleteScheduleDialog
        agentName={agentName}
        item={item}
        deleteWorkflowScheduleAction={actions.deleteWorkflowScheduleAction}
        open={deleteOpen}
        setOpen={setDeleteOpen}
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

function DeleteScheduleDialog({
  agentName,
  item,
  deleteWorkflowScheduleAction,
  open,
  setOpen,
}: {
  agentName: string
  item: WorkflowSchedule
  deleteWorkflowScheduleAction: ScheduleActions["deleteWorkflowScheduleAction"]
  open: boolean
  setOpen: React.Dispatch<React.SetStateAction<boolean>>
}) {
  const [state, action, pending] = React.useActionState(
    async (state: DeleteWorkflowScheduleFormState, formData: FormData) => {
      const result = await deleteWorkflowScheduleAction(agentName, state, formData)
      if (result.success) {
        toast.success("Schedule deleted")
        setOpen(false)
      }
      return result
    },
    {}
  )

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Delete {item.name}?</DialogTitle>
          <DialogDescription>
            Deleting this Workflow schedule removes it permanently. You cannot undo this action.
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
            <input type="hidden" name="name" value={item.name} />
            <input type="hidden" name="workflow_name" value={item.workflow_name} />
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
