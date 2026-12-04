"use client"

import { HoldToConfirm } from "@/components/interior/hold-to-confirm"

import Link from "next/link"
import type { Route } from "next"
import * as React from "react"
import type { ColumnDef } from "@tanstack/react-table"
import type { AdminTableFeatures } from "@/components/admin-data-grid"
import { MoreHorizontal, Pencil, Trash2, CircleAlert } from "lucide-react"
import type { Sandbox } from "@/lib/gateway/client"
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
import { toast } from "sonner"
import type { DeleteSandboxFormState } from "@/data/types"
import { RelativeDateTime } from "@/components/ui/table"
import { UserAvatar } from "@/components/ui/avatar"
import { Status, statuses } from "@/components/status"

type DeleteSandboxAction = (
  name: string,
  state: DeleteSandboxFormState,
  formData: FormData
) => Promise<DeleteSandboxFormState>

export function createSandboxColumns(
  basePath: string,
  deleteSandboxAction: DeleteSandboxAction,
  showOrganization: boolean
): ColumnDef<AdminTableFeatures, Sandbox>[] {
  return [
    {
      accessorKey: "name",
      enableSorting: true,
      header: "Name",
      cell: ({ row }) => {
        const sandbox = row.original

        return (
          <div className="flex min-w-0 items-center gap-2">
            <span className="min-w-0 truncate font-medium">{sandbox.name}</span>
            {showOrganization && sandbox.scope === "Organisation" ? (
              <Badge variant="secondary">Organization</Badge>
            ) : null}
          </div>
        )
      },
    },
    {
      id: "environment",
      header: "Environment",
      accessorFn: (sandbox) => sandbox.environment.state,
      cell: ({ row }) => (
        <Status
          {...statuses.sandboxEnvironment[row.original.environment.state]}
          message={row.original.environment.message}
        />
      ),
    },
    {
      accessorFn: (sandbox) => sandbox.metadata.package_count,
      id: "packages",
      header: "Packages",
      cell: ({ row }) => row.getValue<number>("packages"),
    },
    {
      accessorFn: (sandbox) => sandbox.metadata.allowed_host_count,
      id: "allowed_hosts",
      header: "Allowed hosts",
      cell: ({ row }) => row.getValue<number>("allowed_hosts"),
    },
    {
      accessorFn: (sandbox) => sandbox.inference.models.length,
      id: "models",
      header: "Models / Pools",
    },
    {
      accessorFn: (sandbox) => sandbox.mcp_connection_refs.length,
      id: "mcps",
      header: "MCP",
      cell: ({ row }) => row.getValue<number>("mcps"),
    },
    {
      accessorFn: (sandbox) => sandbox.metadata.skill_count,
      id: "skills",
      header: "Skills",
      cell: ({ row }) => row.getValue<number>("skills"),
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
    {
      id: "actions",
      cell: ({ row }) => {
        const sandbox = row.original

        return (
          <SandboxActions
            basePath={basePath}
            sandbox={sandbox}
            deleteSandboxAction={deleteSandboxAction}
          />
        )
      },
    },
  ]
}

function SandboxActions({
  sandbox,
  basePath,
  deleteSandboxAction,
}: {
  sandbox: Sandbox
  basePath: string
  deleteSandboxAction: DeleteSandboxAction
}) {
  const [open, setOpen] = React.useState(false)
  const referenced = sandbox.metadata.referenced_by_agent

  return (
    <div
      className="flex justify-end"
      onClick={(event) => event.stopPropagation()}
      onKeyDown={(event) => event.stopPropagation()}
    >
      {sandbox.can_modify || sandbox.can_delete ? (
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button variant="ghost" size="icon" className="size-8">
              <span className="sr-only">Open menu</span>
              <MoreHorizontal />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            {sandbox.can_modify ? (
              <DropdownMenuItem asChild>
                <Link href={`${basePath}/update/${sandbox.name}` as Route}>
                  <Pencil />
                  Edit
                </Link>
              </DropdownMenuItem>
            ) : null}
            {sandbox.can_delete ? (
              <DropdownMenuItem
                variant="destructive"
                disabled={referenced}
                onSelect={(event) => {
                  event.preventDefault()
                  setOpen(true)
                }}
              >
                <Trash2 />
                Delete
              </DropdownMenuItem>
            ) : null}
          </DropdownMenuContent>
        </DropdownMenu>
      ) : null}
      <DeleteSandboxDialog
        sandbox={sandbox}
        deleteSandboxAction={deleteSandboxAction}
        open={open}
        setOpen={setOpen}
      />
    </div>
  )
}

function DeleteSandboxDialog({
  sandbox,
  deleteSandboxAction,
  open,
  setOpen,
}: {
  sandbox: Sandbox
  deleteSandboxAction: DeleteSandboxAction
  open: boolean
  setOpen: React.Dispatch<React.SetStateAction<boolean>>
}) {
  const [state, action, pending] = React.useActionState(
    deleteSandboxAction.bind(null, sandbox.name),
    {}
  )

  React.useEffect(() => {
    if (state.success) {
      toast.success("Sandbox deleted")
      setOpen(false)
    }
  }, [setOpen, state.success])

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Delete {sandbox.name}?</DialogTitle>
          <DialogDescription>
            Deleting this Sandbox removes it permanently. You cannot undo this action.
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
            <HoldToConfirm
              pending={pending}
              type="submit"
              variant="destructive"
              disabled={pending || sandbox.metadata.referenced_by_agent}
            >
              <Trash2 />
              Hold to delete
            </HoldToConfirm>
          </form>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
