import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import { Suspense, type ReactNode } from "react"
import { AgentDialog } from "@/app/agent/agent-dialog"
import { AgentTable, AgentTableSkeleton } from "@/app/agent-table"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { Skeleton } from "@/components/ui/skeleton"
import { listAgentsCachedQuery } from "@/data/agent.queries"
import { deleteAgentFormAction, type AgentActionScope } from "@/data/agent.actions"
import { listSandboxesCachedQuery } from "@/data/sandbox.queries"
import { listImmutableSkillsCachedQuery } from "@/data/skill.queries"
import { getWorkspaceScope } from "@/data/workspaces"
import type { Error as GatewayError } from "@/lib/gateway/client"
import * as z from "zod"
import { searchParamStringSchema } from "@/lib/search-params"

export const metadata = { title: "Agents" }

const searchSchema = z.object({
  page_token: searchParamStringSchema,
  sort_by: searchParamStringSchema.pipe(z.enum(["name", "created_at"]).default("created_at")),
  sort_order: searchParamStringSchema.pipe(z.enum(["asc", "desc"]).default("desc")),
})

export default function WorkspaceAgentsPage(
  props: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/agents">
) {
  return (
    <Suspense
      fallback={
        <div role="status" aria-label="Loading agents" className="flex min-w-0 flex-col gap-6">
          <AdministrationPageHeader
            actions={<Skeleton className="h-8 w-28 rounded-md" />}
            title="Agents"
          />
          <AgentTableSkeleton />
        </div>
      }
    >
      <WorkspaceAgents {...props} />
    </Suspense>
  )
}

async function WorkspaceAgents({
  params,
  searchParams,
}: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/agents">) {
  const { orgSlug, workspaceSlug } = await params
  const scope = await getWorkspaceScope(orgSlug, workspaceSlug)
  const page = (body: ReactNode, actions?: ReactNode) => (
    <div className="flex min-w-0 flex-col gap-6">
      <AdministrationPageHeader actions={actions} title="Agents" />
      {body}
    </div>
  )
  if (scope.kind === "error")
    return page(<RequestError title="Could not load this workspace" error={scope.error} />)
  if (scope.kind !== "ready") return page(<AdministrationState kind="forbidden" />)

  const parsed = searchSchema.safeParse(await searchParams)
  if (!parsed.success)
    return page(
      <RequestError
        resetFilters
        title="Invalid agent sorting"
        description="Choose a supported sort field and order."
      />
    )
  const search = parsed.data
  const query = {
    limit: 50,
    page_token: search.page_token,
    sort_by: search.sort_by,
    sort_order: search.sort_order,
  }
  const workspaceId = scope.workspace.id
  const author = scope.workspace.capabilities.agents.author
  const [agents, sandboxes, skills] = await Promise.all([
    listAgentsCachedQuery(query, workspaceId),
    author ? listSandboxesCachedQuery({ limit: 50 }, workspaceId) : undefined,
    author ? listImmutableSkillsCachedQuery(workspaceId) : undefined,
  ])
  const failed = (error: GatewayError) =>
    page(
      error.code === "forbidden" ? (
        <AdministrationState kind="forbidden" />
      ) : (
        <RequestError title="Could not load agents" error={error} />
      )
    )
  if (agents.error) return failed(agents.error)
  const resourcesError = sandboxes?.error ?? skills?.error
  if (resourcesError) return failed(resourcesError)
  if (!author && agents.agents.length === 0) return page(<AdministrationState kind="forbidden" />)

  const workspacePath: AgentActionScope["workspacePath"] = `/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}`
  const actionScope: AgentActionScope = {
    workspaceId,
    workspacePath,
    workspaceType: scope.workspace.type,
  }

  return page(
    <>
      <RememberRoute />
      <AgentTable
        actionScope={actionScope}
        agents={agents.agents}
        canCreate={author}
        immutableSkills={skills?.skills ?? []}
        sandboxes={sandboxes?.sandboxes ?? []}
        hasNextPage={agents.hasNextPage}
        initialHasNextSandboxPage={sandboxes?.hasNextPage ?? false}
        initialNextSandboxPageToken={sandboxes?.nextPageToken ?? ""}
        nextPageToken={agents.nextPageToken}
        sortBy={search.sort_by}
        sortOrder={search.sort_order}
        deleteAgentAction={deleteAgentFormAction.bind(null, actionScope)}
      />
    </>,
    author ? (
      <AgentDialog
        mode="create"
        actionScope={actionScope}
        immutableSkills={skills?.skills ?? []}
        sandboxes={sandboxes?.sandboxes ?? []}
        initialHasNextSandboxPage={sandboxes?.hasNextPage ?? false}
        initialNextSandboxPageToken={sandboxes?.nextPageToken ?? ""}
      />
    ) : undefined
  )
}
