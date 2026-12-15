import { RequestError } from "@/components/request-error"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import { searchParamStringSchema } from "@/lib/search-params"
import { Suspense } from "react"
import { UsersRound } from "lucide-react"
import { AdministrationState } from "@/components/administration"
import { Skeleton } from "@/components/ui/skeleton"
import type { AgentActionScope } from "@/features/agents/actions"
import { getWorkspaceAgentDetail } from "@/data/agent.queries"
import { resolveWorkspace } from "@/data/workspaces"
import {
  AgentShareDialog,
  AgentSharesTable,
  AgentSharesTableSkeleton,
} from "@/features/agents/agent-access-forms"

export const metadata = { title: "Sharing" }

export default function AgentSharingPage(
  props: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/agents/[agentName]/sharing">
) {
  return (
    <Suspense
      fallback={
        <section role="status" aria-label="Loading shares" className="flex min-w-0 flex-col gap-3">
          <div className="flex items-center justify-between gap-4 px-4 md:px-6">
            <h2 className="flex items-center gap-2 text-lg font-medium">
              <UsersRound aria-hidden className="size-4 text-muted-foreground" />
              Current shares
            </h2>
            <Skeleton className="h-8 w-28 rounded-lg" />
          </div>
          <AgentSharesTableSkeleton />
        </section>
      }
    >
      <AgentSharingContent {...props} />
    </Suspense>
  )
}

async function AgentSharingContent({
  params,
  searchParams,
}: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/agents/[agentName]/sharing">) {
  const [{ orgSlug, workspaceSlug, agentName }, { page_token }] = await Promise.all([
    params,
    searchParams,
  ])
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind === "error")
    return <RequestError title="Could not load this workspace" error={scope.error} />
  if (scope.kind !== "ready") {
    return missingRoute()
  }

  const result = await getWorkspaceAgentDetail(scope.workspace.id, agentName, {
    pageToken: searchParamStringSchema.parse(page_token),
  })
  if (result?.error)
    return <RequestError title="Could not load agent details" error={result.error} />
  const detail = result?.data
  if (!detail) {
    return missingRoute()
  }
  if (!detail.agent.capabilities.share) {
    return <AdministrationState kind="forbidden" />
  }

  const actionScope: AgentActionScope = {
    workspaceType: scope.workspace.type,
    workspaceId: scope.workspace.id,
    workspacePath: `/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}`,
  }
  const shareTargets = {
    teams: detail.teams,
    users: detail.users.filter(
      (user) =>
        user.id !== detail.owner.owner_user_id &&
        user.id !== scope.scope.organizationSession.session.user.id
    ),
  }

  return (
    <section className="flex min-w-0 flex-col gap-3">
      <RememberRoute />
      <div className="flex items-center justify-between gap-4 px-4 md:px-6">
        <h2 className="flex items-center gap-2 text-lg font-medium">
          <UsersRound aria-hidden className="size-4 text-muted-foreground" />
          Current shares
        </h2>
        <AgentShareDialog
          actionScope={actionScope}
          agentName={agentName}
          teams={shareTargets.teams}
          users={shareTargets.users}
        />
      </div>
      {detail.shares.length === 0 ? (
        <AdministrationState kind="empty" title="No shares yet" />
      ) : (
        <AgentSharesTable
          actionScope={actionScope}
          agentName={agentName}
          nextPageToken={detail.sharesNextPageToken}
          shares={detail.shares}
          teams={shareTargets.teams}
          users={shareTargets.users}
        />
      )}
    </section>
  )
}
