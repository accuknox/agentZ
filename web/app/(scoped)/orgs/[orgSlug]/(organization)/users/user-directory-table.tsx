"use client"

import type { Route } from "next"
import { type ColumnDef, useTable } from "@tanstack/react-table"
import { useMemo } from "react"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import { Badge } from "@/components/ui/badge"
import { UserIdentity } from "@/components/ui/avatar"
import { TokenTablePagination } from "@/components/table-pagination"
import { EmptyValue, RelativeDateTime } from "@/components/ui/table"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import type { ActiveMember, InvitationRow, MemberDirectory, MemberTab } from "@/data/members"
import { formatAge } from "@/lib/format"
import { cn } from "@/lib/utils"
import { DisabledUserActions, InvitationActions, UserTableActions } from "./member-actions"

const memberLayout = {
  user: { minWidth: 192, lines: 2 },
  assignments: { minWidth: 176, width: 176, hiddenBelow: "@lg", fold: true },
  ownedAgents: { align: "end", minWidth: 112, width: 112, hiddenBelow: "@5xl" },
  sharedAgents: { align: "end", minWidth: 96, width: 96, hiddenBelow: "@5xl" },
  apiKeys: { align: "end", minWidth: 96, width: 96, hiddenBelow: "@5xl" },
  lastActivity: { minWidth: 128, width: 128, hiddenBelow: "@2xl" },
  createdAt: { minWidth: 128, width: 128, hiddenBelow: "@3xl" },
  actions: { align: "end", minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

const invitationLayout = {
  createdAt: { minWidth: 144, width: 144 },
  assignments: { minWidth: 176, hiddenBelow: "@xl", fold: true },
  inviter: { contentMaxWidth: 256, minWidth: 224, hiddenBelow: "@3xl" },
  expiresAt: { minWidth: 128, width: 128 },
  actions: { align: "end", minWidth: 80, width: 80 },
} satisfies Record<string, AdminColumnLayout>

type DirectoryProps = { data?: MemberDirectory; orgSlug: string }

/** Lists one user state, or its loading rows until `data` arrives. */
export function UserDirectoryTable({ tab, ...props }: DirectoryProps & { tab: MemberTab }) {
  return tab === "invited" ? (
    <InvitationTable {...props} />
  ) : (
    <MemberTable disabled={tab === "disabled"} {...props} />
  )
}

function MemberTable({ data, disabled, orgSlug }: DirectoryProps & { disabled: boolean }) {
  "use no memo"

  const members = (disabled ? data?.disabled : data?.active) ?? []
  const columns = useMemo<ColumnDef<AdminTableFeatures, ActiveMember>[]>(
    () => [
      {
        id: "user",
        header: "User",
        cell: ({ row }) => (
          <>
            <UserIdentity
              className="max-w-[calc(25ch+2.5rem)]"
              email={row.original.email}
              image={row.original.image}
              name={row.original.name}
              size="default"
            />
            <span className={cn("mt-1 block pl-10", whileHidden(memberLayout.assignments))}>
              <AssignmentSummary roles={row.original.roles} teams={row.original.teams} />
            </span>
          </>
        ),
      },
      {
        id: "assignments",
        header: "Assignments",
        cell: ({ row }) => (
          <AssignmentSummary roles={row.original.roles} teams={row.original.teams} />
        ),
      },
      { accessorKey: "ownedAgents", header: "Agents" },
      { accessorKey: "sharedAgents", header: "Shared" },
      { accessorKey: "apiKeys", header: "API keys" },
      {
        accessorKey: "lastActivity",
        header: "Last active",
        cell: ({ row }) =>
          row.original.lastActivity ? (
            <RelativeDateTime value={row.original.lastActivity} />
          ) : (
            <EmptyValue />
          ),
      },
      {
        accessorKey: "createdAt",
        header: "Joined",
        cell: ({ row }) => <RelativeDateTime value={row.original.createdAt} />,
      },
      {
        id: "actions",
        header: () => <span className="sr-only">Actions</span>,
        cell: ({ row }) => {
          const Actions = disabled ? DisabledUserActions : UserTableActions
          return <Actions memberId={row.original.id} name={row.original.name} orgSlug={orgSlug} />
        },
      },
    ],
    [disabled, orgSlug]
  )
  const table = useTable({
    columns,
    data: members,
    features: adminTableFeatures,
  })
  return (
    <AdminDataGrid
      ariaLabel={disabled ? "Disabled Users" : "Active Users"}
      emptyState={
        <AdministrationState
          kind="empty"
          title={disabled ? "No disabled users" : "No active users"}
        />
      }
      layout={memberLayout}
      loading={!data}
      pagination={
        data ? (
          <TokenTablePagination
            hasNextPage={data.nextPageToken !== ""}
            nextPageToken={data.nextPageToken}
          />
        ) : undefined
      }
      rowHref={(row) => `/orgs/${orgSlug}/users/${row.id}` as Route}
      rows={members}
      table={table}
    />
  )
}

function InvitationTable({ data, orgSlug }: DirectoryProps) {
  "use no memo"

  const invitations = data?.invited ?? []

  const columns = useMemo<ColumnDef<AdminTableFeatures, InvitationRow>[]>(
    () => [
      {
        accessorKey: "createdAt",
        header: "Created",
        cell: ({ row }) => (
          <>
            <RelativeDateTime value={row.original.createdAt} />
            <span className={cn("mt-1 block", whileHidden(invitationLayout.assignments))}>
              <AssignmentSummary roles={row.original.roles} teams={row.original.teams} />
            </span>
          </>
        ),
      },
      {
        id: "assignments",
        header: "Initial access",
        cell: ({ row }) => (
          <AssignmentSummary roles={row.original.roles} teams={row.original.teams} />
        ),
      },
      {
        id: "inviter",
        header: "Inviter",
        cell: ({ row }) => (
          <UserIdentity
            email={row.original.inviterEmail}
            image={row.original.inviterImage}
            name={row.original.inviterName}
          />
        ),
      },
      {
        accessorKey: "expiresAt",
        header: "Expiry",
        cell: ({ row }) =>
          row.original.expired ? (
            <Tooltip>
              <TooltipTrigger asChild>
                <Badge className="cursor-default" tabIndex={0} variant="destructivePlain">
                  Expired
                </Badge>
              </TooltipTrigger>
              <TooltipContent>{formatAge(row.original.expiresAt)}</TooltipContent>
            </Tooltip>
          ) : (
            <RelativeDateTime value={row.original.expiresAt} />
          ),
      },
      {
        id: "actions",
        header: "Actions",
        cell: ({ row }) => <InvitationActions invitationId={row.original.id} orgSlug={orgSlug} />,
      },
    ],
    [orgSlug]
  )
  const table = useTable({
    columns,
    data: invitations,
    features: adminTableFeatures,
  })
  return (
    <AdminDataGrid
      ariaLabel="Pending Invitations"
      emptyState={<AdministrationState kind="welcome" title="No invitations" />}
      layout={invitationLayout}
      loading={!data}
      pagination={
        data ? (
          <TokenTablePagination
            hasNextPage={data.nextPageToken !== ""}
            nextPageToken={data.nextPageToken}
          />
        ) : undefined
      }
      rows={invitations}
      table={table}
    />
  )
}

function AssignmentSummary({ roles, teams }: { roles: string[]; teams: string[] }) {
  return (
    <span className="text-sm whitespace-nowrap tabular-nums">
      Roles: {roles.length} <span className="text-muted-foreground">·</span> Teams: {teams.length}
    </span>
  )
}
