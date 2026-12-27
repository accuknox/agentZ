import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import { Suspense, type ReactNode } from "react"
import { AgentDialog } from "@/features/agents/agent-dialog"
import { AgentTable, AgentTableSkeleton } from "@/features/agents/agent-table"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { Skeleton } from "@/components/ui/skeleton"
import { listAgentsCachedQuery } from "@/data/agent.queries"
import { deleteAgentFormAction, type AgentActionScope } from "@/features/agents/actions"
import { listSandboxesCachedQuery } from "@/data/sandbox.queries"
import { listImmutableSkillsCachedQuery } from "@/data/skill.queries"
import { resolveWorkspace } from "@/data/workspaces"
import { WorkspaceLimits } from "@/features/workspaces/workspace-health"
import type { Error as GatewayError } from "@/lib/gateway/client"
import { isClusterFailure } from "@/lib/resource-target"
import * as z from "zod"
import { searchParamStringSchema } from "@/lib/search-params"

export const metadata = { title: "Agents" }

const searchSchema = z.object({
  page_token: searchParamStringSchema,
  sort_by: searchParamStringSchema.pipe(z.enum(["name", "created_at"]).default("created_at")),
  sort_order: searchParamStringSchema.pipe(z.enum(["asc", "desc"]).default("desc")),
})

type Content = { body: ReactNode; actions?: ReactNode }

export default function WorkspaceAgentsPage(
  props: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/agents">
) {
  const content = loadAgents(props)
  return (
    <div className="flex min-w-0 flex-col gap-6">
      <AdministrationPageHeader
        actions={
          <Suspense fallback={<Skeleton className="h-8 w-26 rounded-lg" />}>
            <Actions content={content} />
          </Suspense>
        }
        title="Agents"
      />
      <Suspense
        fallback={
          <div role="status" aria-label="Loading agents">
            <AgentTableSkeleton />
          </div>
        }
      >
        <Body content={content} />
      </Suspense>
    </div>
  )
}

async function Actions({ content }: { content: Promise<Content> }) {
  return (await content).actions
}

async function Body({ content }: { content: Promise<Content> }) {
  return (await content).body
}

async function loadAgents({
  params,
  searchParams,
}: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/agents">): Promise<Content> {
  const { orgSlug, workspaceSlug } = await params
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  const page = (body: ReactNode, actions?: ReactNode): Content => ({ body, actions })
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
    author
      ? listSandboxesCachedQuery(
          { limit: 50 },
          { workspaceId, organizationId: scope.scope.organization.id }
        )
      : undefined,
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
  // Agents still list when their cluster cannot. Creating one needs a sandbox, but not a skill.
  const placed = Boolean(scope.workspace.installation_id)
  const resourcesError = [sandboxes?.error, skills?.error].find(
    (error) => error && !(placed && isClusterFailure(error))
  )
  if (resourcesError) return failed(resourcesError)
  const blocker = sandboxes?.error
  if (!author && agents.agents.length === 0) return page(<AdministrationState kind="forbidden" />)

  const workspacePath: AgentActionScope["workspacePath"] = `/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}`
  const actionScope: AgentActionScope = {
    workspaceId,
    workspacePath,
    workspaceType: scope.workspace.type,
  }

  const createAction =
    author && !blocker ? (
      <AgentDialog
        actionScope={actionScope}
        immutableSkills={skills?.skills ?? []}
        sandboxes={sandboxes?.sandboxes ?? []}
        initialNextSandboxPageToken={sandboxes?.nextPageToken ?? ""}
      />
    ) : undefined
  return page(
    <>
      <RememberRoute />
      {placed ? <WorkspaceLimits workspaceId={workspaceId} /> : null}
      {blocker ? (
        <p className="text-sm text-muted-foreground">
          {blocker.code === "cluster_incompatible"
            ? `${blocker.message} Agents already running there continue.`
            : "This cluster cannot be reached. Agents already running there may continue. You can create and edit agents only while it is connected."}
        </p>
      ) : null}
      <AgentTable
        actionScope={actionScope}
        agents={agents.agents}
        canCreate={author && !blocker}
        immutableSkills={skills?.skills ?? []}
        sandboxes={sandboxes?.sandboxes ?? []}
        initialNextSandboxPageToken={sandboxes?.nextPageToken ?? ""}
        nextPageToken={agents.nextPageToken}
        sortBy={search.sort_by}
        sortOrder={search.sort_order}
        deleteAgentAction={deleteAgentFormAction.bind(null, actionScope)}
      />
    </>,
    createAction
  )
}
