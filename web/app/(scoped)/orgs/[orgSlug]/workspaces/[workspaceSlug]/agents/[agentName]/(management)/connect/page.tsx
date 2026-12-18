import { Suspense } from "react"
import { AdministrationState } from "@/components/administration"
import { RequestError } from "@/components/request-error"
import { getWorkspaceAgent, listAllAgentsCachedQuery } from "@/data/agent.queries"
import { listOpenCodeAPIKeysCachedQuery } from "@/data/api-key.queries"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import { resolveWorkspace } from "@/data/workspaces"
import { AgentConnect } from "@/features/agents/agent-connect"
import { APIKeysSectionSkeleton } from "@/features/api-keys/api-keys-section"
import { getEnv } from "@/lib/env"
import { gatewayBaseURL } from "@/lib/gateway/base-url"

export const metadata = { title: "Connect" }

type Props = PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/agents/[agentName]/connect">

export default function AgentConnectPage(props: Props) {
  return (
    <Suspense fallback={<APIKeysSectionSkeleton kind="opencode" />}>
      <AgentConnectContent {...props} />
    </Suspense>
  )
}

async function AgentConnectContent({ params }: Props) {
  const { orgSlug, workspaceSlug, agentName } = await params
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind === "error")
    return <RequestError title="Could not load this workspace" error={scope.error} />
  if (scope.kind !== "ready") return missingRoute()

  const workspaceId = scope.workspace.id
  const [agent, agents, keys] = await Promise.all([
    getWorkspaceAgent(workspaceId, agentName),
    listAllAgentsCachedQuery(workspaceId),
    listOpenCodeAPIKeysCachedQuery(workspaceId, agentName),
  ])
  if (agent?.error) return <RequestError title="Could not load this agent" error={agent.error} />
  if (!agent) return missingRoute()
  if (!agent.data.capabilities.use) return <AdministrationState kind="forbidden" />
  if (agents.error) return <RequestError title="Could not load agents" error={agents.error} />

  const mobileURL = getEnv().OPENCODE_BASE_URL
  return (
    <>
      <RememberRoute />
      <AgentConnect
        workspaceId={workspaceId}
        agentName={agentName}
        agents={agents.agents
          .filter((item) => item.capabilities.use)
          .map(({ name, appearance }) => ({ name, appearance }))}
        keys={keys}
        mobileURL={mobileURL && new URL(mobileURL).origin}
        serverURL={`${gatewayBaseURL()}/api/opencode/${encodeURIComponent(agentName)}`}
      />
    </>
  )
}
