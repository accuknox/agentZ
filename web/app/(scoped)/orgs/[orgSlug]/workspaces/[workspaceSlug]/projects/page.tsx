import { RememberRoute, missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { redirect } from "next/navigation"
import { getWorkspaceScope } from "@/data/workspaces"
import { listAllAgentsCachedQuery } from "@/data/agent.queries"
import { listCodingProjects } from "@/lib/gateway/client"
import { getGatewayServerClient } from "@/lib/gateway/server-client"
import { AdministrationPageHeader } from "@/components/administration"
import { ProjectTableSkeleton } from "@/components/blocks/coding/project-table"
import { Projects } from "@/components/blocks/coding/projects"
import { Skeleton } from "@/components/ui/skeleton"
import { RequestError } from "@/components/request-error"

export const metadata = { title: "Projects" }

type Props = {
  params: Promise<{ orgSlug: string; workspaceSlug: string }>
  searchParams: Promise<{ project?: string; agent?: string }>
}

export default function ProjectsPage(props: Props) {
  return (
    <Suspense
      fallback={
        <div
          role="status"
          aria-label="Loading projects"
          className="flex min-w-0 flex-1 flex-col gap-6"
        >
          <AdministrationPageHeader
            actions={<Skeleton className="h-8 w-32 rounded-md" />}
            title="Projects"
          />
          <ProjectTableSkeleton />
        </div>
      }
    >
      <ProjectsContent {...props} />
    </Suspense>
  )
}

async function ProjectsContent({ params, searchParams }: Props) {
  const [{ orgSlug, workspaceSlug }, search] = await Promise.all([params, searchParams])
  const scope = await getWorkspaceScope(orgSlug, workspaceSlug)
  if (scope.kind === "error")
    return <RequestError title="Could not load this workspace" error={scope.error} />
  if (scope.kind !== "ready" || scope.workspace.type !== "coding") return missingRoute()
  if (search.project)
    redirect(
      `/orgs/${orgSlug}/workspaces/${workspaceSlug}/sessions/new?${new URLSearchParams({ project: search.project, ...(search.agent ? { agent: search.agent } : {}) })}`
    )
  const client = getGatewayServerClient(scope.workspace.id)
  const [projects, agents] = await Promise.all([
    listCodingProjects({ client }),
    listAllAgentsCachedQuery(scope.workspace.id),
  ])
  if (projects.error || agents.error)
    return (
      <div className="flex min-w-0 flex-1 flex-col gap-6">
        <AdministrationPageHeader title="Projects" />
        <RequestError title="Could not load projects" error={projects.error ?? agents.error} />
      </div>
    )
  const usableAgents = agents.agents.filter((agent) => agent.capabilities.use)
  return (
    <>
      <RememberRoute />
      <Projects
        projects={projects.data}
        agentNames={usableAgents.map((agent) => agent.name)}
        workspaceId={scope.workspace.id}
        workspacePath={`/orgs/${orgSlug}/workspaces/${workspaceSlug}`}
      />
    </>
  )
}
