import { RequestError } from "@/components/request-error"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import { Suspense, type ReactNode } from "react"
import { AccessSourceChip, AdministrationState } from "@/components/administration"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  RelativeDateTime,
  TableRow,
} from "@/components/ui/table"
import { UserIdentity } from "@/components/ui/avatar"
import { Field, FieldGroup, FieldLabel } from "@/components/ui/field"
import { AgentIdentitySkeleton } from "@/features/agents/agent-identity-skeleton"
import { Skeleton } from "@/components/ui/skeleton"
import { getWorkspaceAgentDetail } from "@/data/agent.queries"
import type { AgentActionScope } from "@/features/agents/actions"
import { resolveWorkspace } from "@/data/workspaces"
import { AgentOwnerForm } from "@/features/agents/agent-access-forms"

export const metadata = { title: "Ownership" }

export default function AgentOwnershipPage(
  props: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/agents/[agentName]/ownership">
) {
  return (
    <Suspense
      fallback={
        <div role="status" aria-label="Loading ownership" className="flex min-w-0 flex-col gap-6">
          <section className="flex min-w-0 flex-col gap-3">
            <h2 className="px-4 text-lg font-medium md:px-6">Transfer ownership</h2>
            <div className="border-b px-4 pb-6 md:px-6">
              <div aria-hidden className="flex max-w-3xl flex-col gap-5">
                <FieldGroup>
                  <Field>
                    <FieldLabel required>New owner</FieldLabel>
                    <Skeleton className="h-8 w-full rounded-lg" />
                  </Field>
                </FieldGroup>
                <div className="flex justify-end">
                  <Skeleton className="h-8 w-36 rounded-lg" />
                </div>
              </div>
            </div>
          </section>
          <OwnershipSection />
        </div>
      }
    >
      <AgentOwnershipContent {...props} />
    </Suspense>
  )
}

async function AgentOwnershipContent({
  params,
}: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/agents/[agentName]/ownership">) {
  const { orgSlug, workspaceSlug, agentName } = await params
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind === "error")
    return <RequestError title="Could not load this workspace" error={scope.error} />
  if (scope.kind !== "ready") {
    return missingRoute()
  }

  const result = await getWorkspaceAgentDetail(scope.workspace.id, agentName)
  if (result?.error)
    return <RequestError title="Could not load agent details" error={result.error} />
  const detail = result?.data
  if (!detail) {
    return missingRoute()
  }
  if (!detail.agent.capabilities.manage_ownership) {
    return <AdministrationState kind="forbidden" />
  }

  const actionScope: AgentActionScope = {
    workspaceType: scope.workspace.type,
    workspaceId: scope.workspace.id,
    workspacePath: `/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}`,
  }

  return (
    <div className="flex min-w-0 flex-col gap-6">
      <RememberRoute />
      <AgentOwnerForm
        actionScope={actionScope}
        agentName={agentName}
        ownerUserId={detail.owner.owner_user_id}
        users={detail.ownerCandidates}
      />
      <OwnershipSection
        values={{
          Owner: (
            <UserIdentity
              email={detail.ownerTarget?.email}
              image={detail.ownerTarget?.image}
              name={detail.ownerLabel}
            />
          ),
          Creator: (
            <UserIdentity
              email={detail.creatorTarget?.email}
              image={detail.creatorTarget?.image}
              name={detail.creatorLabel}
            />
          ),
          Source: <AccessSourceChip source="Ownership" />,
          "Last transfer":
            detail.owner.updated_at === detail.owner.created_at ? (
              "Never"
            ) : (
              <RelativeDateTime value={detail.owner.updated_at} />
            ),
        }}
      />
    </div>
  )
}

const ownershipFields = ["Owner", "Creator", "Source", "Last transfer"] as const

function OwnershipSection({
  values,
}: {
  values?: Record<(typeof ownershipFields)[number], ReactNode>
}) {
  return (
    <section className="min-w-0 space-y-3">
      <h2 className="px-4 text-lg font-medium md:px-6">Ownership</h2>
      <div className="w-full min-w-0 border-b">
        <Table aria-label="Ownership authority">
          <TableHeader>
            <TableRow>
              <TableHead>Field</TableHead>
              <TableHead>Value</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {ownershipFields.map((field) => (
              <TableRow key={field}>
                <TableCell>{field}</TableCell>
                <TableCell>
                  {values ? (
                    values[field]
                  ) : field === "Owner" || field === "Creator" ? (
                    <AgentIdentitySkeleton />
                  ) : (
                    <Skeleton className="h-4 w-20" />
                  )}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
    </section>
  )
}
