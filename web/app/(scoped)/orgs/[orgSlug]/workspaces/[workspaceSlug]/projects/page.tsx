import { RememberRoute, missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { redirect } from "next/navigation"
import { resolveWorkspace } from "@/data/workspaces"
import { listAllAgentsCachedQuery } from "@/data/agent.queries"
import { listCodingProjects } from "@/lib/gateway/client"
import { getGatewayServerClient } from "@/lib/gateway/server-client"
import { AdministrationPageHeader } from "@/components/administration"
import { ProjectTableSkeleton } from "@/features/coding/project-table"
import { Projects } from "@/features/coding/projects"
import { Skeleton } from "@/components/ui/skeleton"
import { RequestError } from "@/components/request-error"
import { searchParamStringSchema } from "@/lib/search-params"

export const metadata = { title: "Projects" }

type Props = PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/projects">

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
            actions={<Skeleton className="h-8 w-32 rounded-lg" />}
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
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind === "error")
    return <RequestError title="Could not load this workspace" error={scope.error} />
  if (scope.kind !== "ready" || scope.workspace.type !== "coding") return missingRoute()
  const project = searchParamStringSchema.parse(search.project)
  if (project) {
    const agent = searchParamStringSchema.parse(search.agent)
    const query = new URLSearchParams({ project, ...(agent && { agent }) })
    redirect(`/orgs/${orgSlug}/workspaces/${workspaceSlug}/sessions/new?${query}`)
  }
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
