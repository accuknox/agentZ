"use client"

import { ConfirmDeleteDialog } from "@/components/confirm-delete-dialog"
import Link from "next/link"
import { targetHref } from "@/lib/resource-target"
import * as React from "react"
import type { ColumnDef } from "@tanstack/react-table"
import type { AdminTableFeatures } from "@/components/admin-data-grid"
import { MoreHorizontal, Pencil, Trash2 } from "lucide-react"
import type { Sandbox } from "@/lib/gateway/client"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import type { FormState } from "@/data/types"
import { RelativeDateTime } from "@/components/ui/table"
import { UserAvatar } from "@/components/ui/avatar"
import { Status, statuses } from "@/components/status"

type DeleteSandboxAction = (
  name: string,
  state: FormState,
  formData: FormData
) => Promise<FormState>

export function createSandboxColumns(
  basePath: string,
  deleteSandboxAction: DeleteSandboxAction,
  showOrganization: boolean,
  target?: string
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
      header: "Status",
      accessorFn: (sandbox) => sandbox.state,
      cell: ({ row }) => {
        const { state, environment } = row.original
        if (state === "saved") return <Status status="pending" label="Saved" />
        if (state === "applying")
          return <Status status="running" label="Applying" message={environment.message} />
        return <Status {...statuses.sandboxEnvironment[state]} message={environment.message} />
      },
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
            target={target}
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
  target,
  deleteSandboxAction,
}: {
  sandbox: Sandbox
  basePath: string
  target?: string
  deleteSandboxAction: DeleteSandboxAction
}) {
  const [open, setOpen] = React.useState(false)
  const [attempt, setAttempt] = React.useState({ revision: sandbox.revision, operation: "" })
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
                <Link href={targetHref(`${basePath}/update/${sandbox.name}`, target)}>
                  <Pencil />
                  Edit
                </Link>
              </DropdownMenuItem>
            ) : null}
            {sandbox.can_delete ? (
              <DropdownMenuItem
                variant="destructive"
                disabled={referenced}
                onSelect={() => {
                  setAttempt({ revision: sandbox.revision, operation: crypto.randomUUID() })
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
      <ConfirmDeleteDialog
        open={open}
        onOpenChange={setOpen}
        title={`Delete ${sandbox.name}?`}
        description="Deleting this Sandbox removes it permanently. You cannot undo this action."
        action={deleteSandboxAction.bind(null, sandbox.name)}
        fields={attempt}
        success="Sandbox deletion requested"
        disabled={referenced}
      />
    </div>
  )
}
