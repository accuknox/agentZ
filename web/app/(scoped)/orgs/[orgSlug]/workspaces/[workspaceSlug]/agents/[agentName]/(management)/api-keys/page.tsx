import { Suspense } from "react"
import { AdministrationState } from "@/components/administration"
import { RequestError } from "@/components/request-error"
import { getWorkspaceAgent, listAllAgentsCachedQuery } from "@/data/agent.queries"
import { listOpenCodeAPIKeysCachedQuery } from "@/data/api-key.queries"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import { resolveWorkspace } from "@/data/workspaces"
import { AgentAPIKeys, AgentAPIKeysSkeleton } from "@/features/agents/agent-api-keys"
import { getEnv } from "@/lib/env"
import { gatewayBaseURL } from "@/lib/gateway/base-url"

export const metadata = { title: "API keys" }

type Props = PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/agents/[agentName]/api-keys">

export default function AgentAPIKeysPage(props: Props) {
  return (
    <Suspense fallback={<AgentAPIKeysSkeleton />}>
      <AgentAPIKeysContent {...props} />
    </Suspense>
  )
}

async function AgentAPIKeysContent({ params }: Props) {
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
      <AgentAPIKeys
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
