"use client"

import { HoldToConfirm } from "@/components/interior/hold-to-confirm"
import { AgentAvatar } from "@/components/interior/agent-presence"

import * as React from "react"
import type { CellContext, ColumnDef } from "@tanstack/react-table"
import Link from "next/link"
import {
  CheckCircle2,
  CircleDashed,
  LoaderCircle,
  type LucideIcon,
  Moon,
  MoreHorizontal,
  Pencil,
  Settings,
  Trash2,
  XCircle,
  CircleAlert,
} from "lucide-react"
import type { Agent, AgentStatus, Sandbox, Skill } from "@/lib/gateway/client"
import { AgentDialog } from "@/app/agent/agent-dialog"
import { AlertDescription, Alert } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { UserAvatar } from "@/components/ui/avatar"
import { toast } from "sonner"
import { RelativeDateTime } from "@/components/ui/table"
import type { AgentActionScope } from "@/data/agent.actions"
import type { DeleteAgentFormState } from "@/data/types"

type DeleteAgentAction = (
  agentName: string,
  state: DeleteAgentFormState,
  formData: FormData
) => Promise<DeleteAgentFormState>

const agentStatusMeta = {
  READY: { icon: CheckCircle2, label: "Ready", variant: "success" },
  SLEEPING: { icon: Moon, label: "Sleeping", variant: "pending" },
  WAKING: { icon: LoaderCircle, label: "Waking up", variant: "pending" },
  PROGRESSING: { icon: LoaderCircle, label: "Getting ready", variant: "pending" },
  DEGRADED: { icon: XCircle, label: "Couldn't wake", variant: "destructive" },
  UNSPECIFIED: { icon: CircleDashed, label: "Unknown", variant: "pending" },
  DELETED: { icon: Trash2, label: "Deleted", variant: "destructive" },
} satisfies Record<
  AgentStatus,
  {
    icon: LucideIcon
    label: string
    variant: React.ComponentProps<typeof Badge>["variant"]
  }
>

export const AgentTableContext = React.createContext<{
  deleteAgentAction: DeleteAgentAction
  immutableSkills: Skill[]
  sandboxes: Sandbox[]
  initialHasNextSandboxPage: boolean
  initialNextSandboxPageToken: string
  actionScope: AgentActionScope
} | null>(null)

// Stable cell components preserve open dialogs when server data refreshes.
export const agentColumns: ColumnDef<Agent>[] = [
  {
    accessorKey: "name",
    enableSorting: true,
    header: "Name",
    cell: ({ row }) => {
      const agent = row.original

      return (
        <span className="flex min-w-0 items-center gap-2 font-medium">
          <AgentAvatar appearance={agent.appearance} size={20} />
          <span className="truncate">{agent.name}</span>
        </span>
      )
    },
  },
  {
    accessorKey: "status",
    header: "Status",
    cell: ({ row }) => {
      const status = row.original.status
      const meta = agentStatusMeta[status]

      return (
        <Badge variant={meta.variant}>
          <meta.icon
            aria-hidden="true"
            className={
              status === "PROGRESSING" || status === "WAKING"
                ? "motion-safe:animate-spin"
                : undefined
            }
            data-icon="inline-start"
          />
          {meta.label}
        </Badge>
      )
    },
  },
  {
    accessorKey: "created_by",
    header: "Created by",
    cell: ({ row }) => <UserAvatar {...row.original.created_by} />,
  },
  {
    accessorKey: "last_modified_by",
    header: "Modified by",
    cell: ({ row }) => <UserAvatar {...row.original.last_modified_by} />,
  },
  {
    accessorKey: "created_at",
    enableSorting: true,
    header: "Created at",
    cell: ({ row }) => <RelativeDateTime value={row.getValue("created_at")} />,
  },
  { id: "actions", cell: AgentActions },
]

function AgentActions({ row }: CellContext<Agent, unknown>) {
  const context = React.useContext(AgentTableContext)
  if (!context) throw new Error("AgentTableContext is missing")
  const {
    deleteAgentAction,
    immutableSkills,
    sandboxes,
    initialHasNextSandboxPage,
    initialNextSandboxPageToken,
    actionScope,
  } = context
  const agent = row.original
  const [deleteOpen, setDeleteOpen] = React.useState(false)
  const [editOpen, setEditOpen] = React.useState(false)

  return (
    <div className="flex justify-end">
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="ghost" size="icon" className="size-8">
            <span className="sr-only">Open menu</span>
            <MoreHorizontal />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuItem asChild>
            <Link href={`${actionScope.workspacePath}/agents/${encodeURIComponent(agent.name)}`}>
              <Settings />
              Settings
            </Link>
          </DropdownMenuItem>
          {agent.capabilities.modify ? (
            <DropdownMenuItem onSelect={() => setEditOpen(true)}>
              <Pencil />
              Edit
            </DropdownMenuItem>
          ) : null}
          {agent.capabilities.delete ? (
            <DropdownMenuItem variant="destructive" onSelect={() => setDeleteOpen(true)}>
              <Trash2 />
              Delete
            </DropdownMenuItem>
          ) : null}
        </DropdownMenuContent>
      </DropdownMenu>
      {agent.capabilities.modify ? (
        <AgentDialog
          mode="update"
          actionScope={actionScope}
          agentName={agent.name}
          initialAutoArchiveHours={agent.auto_archive_hours}
          initialAppearance={agent.appearance}
          initialSandboxName={agent.sandbox.name}
          initialBrowserEnabled={agent.browser.enabled}
          initialMemoryEnabled={agent.memory.enabled}
          initialSkills={agent.skills}
          initialInstruction={agent.opencode?.instruction}
          immutableSkills={immutableSkills}
          sandboxes={sandboxes}
          initialHasNextSandboxPage={initialHasNextSandboxPage}
          initialNextSandboxPageToken={initialNextSandboxPageToken}
          open={editOpen}
          onOpenChangeAction={setEditOpen}
        />
      ) : null}
      {agent.capabilities.delete ? (
        <DeleteAgentDialog
          agent={agent}
          deleteAgentAction={deleteAgentAction}
          open={deleteOpen}
          setOpen={setDeleteOpen}
        />
      ) : null}
    </div>
  )
}

function DeleteAgentDialog({
  agent,
  deleteAgentAction,
  open,
  setOpen,
}: {
  agent: Agent
  deleteAgentAction: DeleteAgentAction
  open: boolean
  setOpen: React.Dispatch<React.SetStateAction<boolean>>
}) {
  const [state, action, pending] = React.useActionState(
    deleteAgentAction.bind(null, agent.name),
    {}
  )

  React.useEffect(() => {
    if (state.success) {
      toast.success("Agent deleted")
      setOpen(false)
    }
  }, [setOpen, state.success])

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Delete {agent.name}?</DialogTitle>
          <DialogDescription>
            Deleting this Agent removes it permanently. You cannot undo this action.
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
