import { EffectiveAccessSkeleton } from "@/features/members/effective-access-skeleton"
import Link from "next/link"
import type { Route } from "next"
import { Suspense, type ReactNode } from "react"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import { removeMembershipAction } from "@/features/members/actions"
import { AdministrationState } from "@/components/administration"
import { AssignmentForm } from "@/components/assignment-form"
import { DestructiveConfirmationDialog } from "@/components/destructive-confirmation-dialog"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import {
  Table,
  TableBody,
  TableCell,
  EmptyValue,
  TableHead,
  TableHeader,
  RelativeDateTime,
  TableRow,
} from "@/components/ui/table"
import { getEffectiveAccessDetail } from "@/data/access"
import {
  getMemberIdentity,
  getMemberInvitationOptions,
  getMemberAgents,
  getMemberApiKeys,
  getMemberActivity,
} from "@/data/members"
import { getDestructiveImpact } from "@/data/operations"
import { AccessDetailView } from "./access-detail-view"
import { RestoreMembershipButton } from "./member-actions"
import { ActivityTable } from "@/features/event-trail/event-trail-event"

type Tab = "summary" | "access" | "agents" | "keys" | "activity"

type UserDetailProps = {
  params: PageProps<"/orgs/[orgSlug]/users/[memberId]">["params"]
  tab?: Tab
}

type TabProps = {
  data: NonNullable<Awaited<ReturnType<typeof getMemberIdentity>>>
  orgSlug: string
}

export function UserDetail({ params, tab = "summary" }: UserDetailProps) {
  return (
    <Suspense fallback={skeletons[tab]}>
      <UserDetailContent params={params} tab={tab} />
    </Suspense>
  )
}

async function UserDetailContent({ params, tab }: Required<UserDetailProps>) {
  const { memberId, orgSlug } = await params
  const data = await getMemberIdentity(orgSlug, memberId)
  if (data === undefined) return <AdministrationState kind="forbidden" />
  if (data === null) return missingRoute()
  const Content = tabs[tab]
  return (
    <>
      <RememberRoute />
      <Content data={data} orgSlug={orgSlug} />
    </>
  )
}

const membershipFields = ["Roles", "Teams", "Joined", "Last activity"] as const

function Membership({
  children,
  label,
  values,
}: {
  children?: ReactNode
  label: string
  values: Record<(typeof membershipFields)[number], ReactNode>
}) {
  return (
    <section className="min-w-0 space-y-3">
      <h2 className="px-4 text-lg font-medium md:px-6">Membership</h2>
      <div className="w-full min-w-0 border-b">
        <Table aria-label={label}>
          <TableBody>
            {membershipFields.map((field) => (
              <TableRow key={field}>
                <TableHead scope="row">{field}</TableHead>
                <TableCell>{values[field]}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
      {children}
    </section>
  )
}

function Summary({ data, orgSlug }: TabProps) {
  return (
    <Membership
      label={`${data.member.name} membership summary`}
      values={{
        Roles: <AssignmentList values={data.member.roles} />,
        Teams: <AssignmentList values={data.member.teams} />,
        Joined: <RelativeDateTime value={data.member.createdAt} />,
        "Last activity": data.member.lastActivity ? (
          <RelativeDateTime value={data.member.lastActivity} />
        ) : (
          <EmptyValue />
        ),
      }}
    >
      <Suspense fallback={null}>
        <MembershipActions data={data} orgSlug={orgSlug} />
      </Suspense>
    </Membership>
  )
}

function AssignmentList({ values }: { values: string[] }) {
  if (!values.length) return <EmptyValue />

  return (
    <span>
      {values.slice(0, 3).join(", ")}
      {values.length > 3 ? (
        <span className="text-muted-foreground"> · +{values.length - 3}</span>
      ) : null}
    </span>
  )
}

async function MembershipActions({ data, orgSlug }: TabProps) {
  const [disableImpact, removeImpact] = data.self
    ? [null, null]
    : await Promise.all([
        data.member.disabledAt
          ? null
          : getDestructiveImpact(orgSlug, {
              operation: "membership_disable",
              targetId: data.member.id,
              targetType: "organization_membership",
            }),
        getDestructiveImpact(orgSlug, {
          operation: "membership_remove",
          targetId: data.member.id,
          targetType: "organization_membership",
        }),
      ])

  return disableImpact || removeImpact ? (
    <section className="flex max-w-3xl flex-col gap-4 px-4 pt-3 pb-6 sm:flex-row sm:items-center sm:justify-between md:px-6">
      <div>
        <h2 className="text-lg font-medium">Membership actions</h2>
        <p className="mt-1 text-sm text-muted-foreground">
          {data.member.disabledAt
            ? "Restore access or remove this Membership permanently."
            : "Revoke access temporarily or remove this Membership permanently."}
        </p>
      </div>
      <div className="flex flex-wrap gap-2">
        {data.member.disabledAt && removeImpact ? (
          <RestoreMembershipButton memberId={data.member.id} orgSlug={orgSlug} />
        ) : null}
        {disableImpact ? (
          <DestructiveConfirmationDialog
            action={removeMembershipAction.bind(
              null,
              orgSlug,
              data.member.id,
              "membership_disable"
            )}
            confirmation={disableImpact.confirmation}
            fingerprint={disableImpact.fingerprint}
            items={disableImpact.items}
            kind="disable"
            submitLabel="Disable Membership"
            successMessage="User disabled"
            title={`Disable ${disableImpact.targetLabel}?`}
          />
        ) : null}
        {removeImpact ? (
          <DestructiveConfirmationDialog
            action={removeMembershipAction.bind(null, orgSlug, data.member.id, "membership_remove")}
            confirmation={removeImpact.confirmation}
            fingerprint={removeImpact.fingerprint}
            items={removeImpact.items}
            submitLabel="Remove Membership"
            successMessage="User removed"
            title={`Remove ${removeImpact.targetLabel}?`}
          />
        ) : null}
      </div>
    </section>
  ) : null
}

async function UserAccess({ data, orgSlug }: TabProps) {
  const [detail, options] = await Promise.all([
    getEffectiveAccessDetail(orgSlug, data.member.id),
    data.member.disabledAt ? null : getMemberInvitationOptions(orgSlug),
  ])
  if (!data.member.disabledAt && !options) return <AdministrationState kind="forbidden" />
  if (!detail)
    return <AdministrationState kind={detail === undefined ? "forbidden" : "not-found"} />
  return (
    <div className="flex min-w-0 flex-col gap-8 pb-6">
      {options ? (
        <AssignmentForm
          kind="member"
          memberId={data.member.id}
          name={data.member.name}
          orgSlug={orgSlug}
          roleIds={data.member.roleIds}
          roles={options.roles}
          teamIds={data.member.teamIds}
          teams={options.teams}
        />
      ) : null}
      <AccessDetailView detail={detail} />
    </div>
  )
}

// Narrow tables fold the hidden columns under the first cell. The status or action stays visible.
const agentColumns = {
  agent: "",
  workspace: "hidden @md:table-cell",
  updated: "hidden @lg:table-cell",
  ownership: "text-right",
}

function AgentsTable({ children, label }: { children: ReactNode; label: string }) {
  return (
    <div className="w-full min-w-0 border-b">
      <Table aria-label={label}>
        <TableHeader>
          <TableRow>
            <TableHead>Agent</TableHead>
            <TableHead className={agentColumns.workspace}>Workspace</TableHead>
            <TableHead className={agentColumns.updated}>Updated</TableHead>
            <TableHead className={agentColumns.ownership}>Ownership</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>{children}</TableBody>
      </Table>
    </div>
  )
}

async function OwnedAgents({ data, orgSlug }: TabProps) {
  const agents = await getMemberAgents(orgSlug, data.member.id)
  if (!agents) return <AdministrationState kind="forbidden" />
  if (!agents.length) return <AdministrationState kind="empty" title="No owned Agents" />
  return (
    <AgentsTable label={`${data.member.name} owned Agents`}>
      {agents.map((agent) => (
        <TableRow key={`${agent.workspaceSlug}:${agent.name}`}>
          <TableCell>
            <span className="block truncate font-medium">{agent.name}</span>
            <span className="mt-1 block truncate text-xs text-muted-foreground @lg:hidden">
              <span className="@md:hidden">{agent.workspace} · </span>
              <RelativeDateTime value={agent.updatedAt} />
            </span>
          </TableCell>
          <TableCell className={agentColumns.workspace}>{agent.workspace}</TableCell>
          <TableCell className={agentColumns.updated}>
            <RelativeDateTime value={agent.updatedAt} />
          </TableCell>
          <TableCell className={agentColumns.ownership}>
            <Button asChild size="sm" variant="outline">
              <Link
                href={
                  `/orgs/${orgSlug}/workspaces/${agent.workspaceSlug}/agents/${encodeURIComponent(agent.name)}/ownership` as Route
                }
              >
                Transfer
              </Link>
            </Button>
          </TableCell>
        </TableRow>
      ))}
    </AgentsTable>
  )
}

const keyColumns = {
  key: "",
  workspace: "hidden @md:table-cell",
  status: "",
  created: "hidden @lg:table-cell",
}

function KeysTable({ children, label }: { children: ReactNode; label: string }) {
  return (
    <div className="w-full min-w-0 border-b">
      <Table aria-label={label}>
        <TableHeader>
          <TableRow>
            <TableHead>Key</TableHead>
            <TableHead className={keyColumns.workspace}>Workspace</TableHead>
            <TableHead>Status</TableHead>
            <TableHead className={keyColumns.created}>Created</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>{children}</TableBody>
      </Table>
    </div>
  )
}

async function APIKeys({ data, orgSlug }: TabProps) {
  const apiKeys = await getMemberApiKeys(orgSlug, data.member.id)
  if (!apiKeys) return <AdministrationState kind="forbidden" />
  if (!apiKeys.length) return <AdministrationState kind="empty" title="No API keys" />
  return (
    <KeysTable label={`${data.member.name} API keys`}>
      {apiKeys.map((key) => (
        <TableRow key={key.id}>
          <TableCell>
            <span className="block truncate font-medium">{key.name}</span>
            <span className="mt-1 block truncate text-xs text-muted-foreground @lg:hidden">
              <span className="@md:hidden">{key.workspace} · </span>
              <RelativeDateTime value={key.createdAt} />
            </span>
          </TableCell>
          <TableCell className={keyColumns.workspace}>{key.workspace}</TableCell>
          <TableCell>
            <Badge variant={key.revokedAt ? "destructive" : "success"}>
              {key.revokedAt ? "Revoked" : "Active"}
            </Badge>
          </TableCell>
          <TableCell className={keyColumns.created}>
            <RelativeDateTime value={key.createdAt} />
          </TableCell>
        </TableRow>
      ))}
    </KeysTable>
  )
}

const tabs = {
  summary: Summary,
  access: UserAccess,
  agents: OwnedAgents,
  keys: APIKeys,
  activity: async ({ data, orgSlug }) => {
    const activity = await getMemberActivity(orgSlug, data.member.id)
    if (!activity) return <AdministrationState kind="forbidden" />
    return <ActivityTable events={activity} label={`${data.member.name} activity`} />
  },
} satisfies Record<Tab, (props: TabProps) => ReactNode | Promise<ReactNode>>

const cellSkeletons: Record<string, ReactNode> = {
  ownership: <Skeleton className="ml-auto h-7 w-24" />,
  status: <Skeleton className="h-5 w-16 rounded-full" />,
}

/** Loading rows for a table whose first column shows a second line while others are hidden. */
function skeletonRows(columns: Record<string, string>) {
  return Array.from({ length: 3 }, (_, index) => (
    <TableRow aria-hidden key={index}>
      {Object.entries(columns).map(([column, className], columnIndex) => (
        <TableCell className={className} key={column}>
          {cellSkeletons[column] ?? (
            <Skeleton className="inline-block h-4 w-3/4 max-w-40 align-middle" />
          )}
          {columnIndex === 0 ? <Skeleton className="mt-2 h-3 w-1/2 max-w-32 @lg:hidden" /> : null}
        </TableCell>
      ))}
    </TableRow>
  ))
}

const valueSkeleton = <Skeleton className="h-4 w-32" />

const skeletons = {
  summary: (
    <Membership
      label="Loading membership"
      values={{
        Roles: valueSkeleton,
        Teams: valueSkeleton,
        Joined: valueSkeleton,
        "Last activity": valueSkeleton,
      }}
    >
      <div className="flex max-w-3xl flex-col gap-4 px-4 pt-3 pb-6 sm:flex-row sm:items-center sm:justify-between md:px-6">
        <div className="min-w-0">
          <div className="flex h-6 items-center">
            <Skeleton className="h-4 w-40" />
          </div>
          <div className="mt-1 flex h-5 items-center">
            <Skeleton className="h-3.5 w-96 max-w-full" />
          </div>
        </div>
        <div className="flex flex-wrap gap-2">
          <Skeleton className="h-8 w-46" />
          <Skeleton className="h-8 w-46" />
        </div>
      </div>
    </Membership>
  ),
  access: (
    <div className="flex min-w-0 flex-col gap-8 pb-6">
      <div
        aria-label="Loading roles and access"
        className="flex max-w-3xl min-w-0 flex-col gap-5 px-4 md:px-6"
        role="status"
      >
        <div>
          <div className="flex h-7 items-center">
            <Skeleton className="h-5 w-32" />
          </div>
          <div className="mt-1 flex h-5 items-center">
            <Skeleton className="h-3.5 w-80 max-w-full" />
          </div>
        </div>
        <div className="grid gap-5 sm:grid-cols-2">
          {["w-20", "w-12"].map((label) => (
            <div className="flex flex-col gap-2" key={label}>
              <div className="flex h-5 items-center">
                <Skeleton className={`h-3.5 ${label}`} />
              </div>
              <Skeleton className="h-8 w-full" />
            </div>
          ))}
        </div>
        <div className="flex justify-end">
          <Skeleton className="h-8 w-40" />
        </div>
      </div>
      <EffectiveAccessSkeleton />
    </div>
  ),
  agents: <AgentsTable label="Loading owned Agents">{skeletonRows(agentColumns)}</AgentsTable>,
  keys: <KeysTable label="Loading API keys">{skeletonRows(keyColumns)}</KeysTable>,
  activity: <ActivityTable label="Loading activity" />,
} satisfies Record<Tab, ReactNode>
