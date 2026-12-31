import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { AdministrationState } from "@/components/administration"
import { listAgentsCachedQuery } from "@/data/agent.queries"
import { resolveWorkspace } from "@/data/workspaces"
import { SkillsClient, SkillsSkeleton } from "@/features/skills/skills-client"

export const metadata = { title: "Skills" }

export default function WorkspaceSkillsPage(
  props: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/skills">
) {
  return (
    <Suspense fallback={<SkillsSkeleton workspace />}>
      <WorkspaceSkills {...props} />
    </Suspense>
  )
}

async function WorkspaceSkills({
  params,
}: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/skills">) {
  const { orgSlug, workspaceSlug } = await params
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind === "error")
    return <RequestError title="Could not load this workspace" error={scope.error} />
  if (scope.kind !== "ready") return <AdministrationState kind="forbidden" />
  const result = await listAgentsCachedQuery(undefined, scope.workspace.id)
  const agents = result.error ? [] : result.agents
  if (!scope.workspace.capabilities.skills.read && agents.length === 0) {
    return <AdministrationState kind="forbidden" />
  }
  return (
    <>
      <RememberRoute />
      <SkillsClient
        agents={agents}
        canCreateImmutable={scope.workspace.capabilities.skills.create}
        canReadImmutable={scope.workspace.capabilities.skills.read}
        pageScope={{
          kind: "workspace",
          organizationName: scope.scope.organization.name,
          workspaceName: scope.workspace.name,
        }}
        scope={{
          organizationId: scope.scope.organization.id,
          workspaceId: scope.workspace.id,
        }}
      />
    </>
  )
}
