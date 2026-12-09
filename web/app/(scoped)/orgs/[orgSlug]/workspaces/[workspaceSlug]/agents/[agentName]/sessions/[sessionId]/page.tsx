import { RememberRoute, missingRoute } from "@/data/route-memory"
import {
  getChatSessionState,
  getCodingThread,
  listAgents,
  type Workspace,
} from "@/lib/gateway/client"
import { getGatewayServerClient } from "@/lib/gateway/server-client"
import type { Metadata } from "next"
import { cache, Suspense } from "react"
import { ChatFrame, ChatShell, ChatSkeleton } from "@/components/blocks/chat/chat-shell"
import { getWorkspaceScope } from "@/data/workspaces"
import { RequestError } from "@/components/request-error"

type ChatPageParams = Promise<{
  agentName: string
  orgSlug: string
  sessionId: string
  workspaceSlug: string
}>

type ChatPageProps = {
  params: ChatPageParams
}

// Metadata shares the lookup. The gateway knows every conversation, so the
// page renders without waking or calling the Agent.
const loadChat = cache(
  async (workspaceId: string, type: Workspace["type"], agentName: string, sessionId: string) => {
    const client = getGatewayServerClient(workspaceId)
    const agents = await listAgents({ client, query: { agent_name: [agentName], limit: 1 } })
    if (agents.error) return { error: agents.error }
    const agent = agents.data.agents.find((item) => item.name === agentName)
    if (!agent) return missingRoute()
    const [state, coding] = await Promise.all([
      getChatSessionState({ client, path: { agentName, sessionId } }),
      type === "coding"
        ? getCodingThread({ client, path: { agentName, sessionId } })
        : Promise.resolve(undefined),
    ])
    if (state.response?.status === 404 || coding?.response?.status === 404) return missingRoute()
    if (state.error) return { error: state.error }
    if (coding?.error) return { error: coding.error }
    return {
      agentStatus: agent.status,
      coding: coding?.data,
      title: state.data.title.trim() || sessionId,
    }
  }
)

export async function generateMetadata({ params }: ChatPageProps): Promise<Metadata> {
  const { agentName, orgSlug, sessionId, workspaceSlug } = await params
  const scope = await getWorkspaceScope(orgSlug, workspaceSlug)
  const chat =
    scope.kind === "ready"
      ? await loadChat(scope.workspace.id, scope.workspace.type, agentName, sessionId)
      : undefined
  return { title: { absolute: `${agentName} - ${chat?.title ?? sessionId} | AgentZ` } }
}

export default function ChatPage({ params }: ChatPageProps) {
  return (
    <Suspense fallback={<ChatSkeleton draft={false} />}>
      <ChatPageContent params={params} />
    </Suspense>
  )
}

async function ChatPageContent({ params }: ChatPageProps) {
  const { agentName, orgSlug, sessionId, workspaceSlug } = await params
  const scope = await getWorkspaceScope(orgSlug, workspaceSlug)
  if (scope.kind === "error")
    return (
      <ChatFrame>
        <RequestError title="Could not load this workspace" error={scope.error} />
      </ChatFrame>
    )
  if (scope.kind !== "ready") {
    return missingRoute()
  }
  const chat = await loadChat(scope.workspace.id, scope.workspace.type, agentName, sessionId)
  if (chat.error)
    return (
      <ChatFrame>
        <RequestError title="Could not load this conversation" error={chat.error} />
      </ChatFrame>
    )
  return (
    <div className="relative flex h-full min-h-0 flex-1 flex-col overflow-hidden">
      <RememberRoute />
      <ChatShell
        codingThread={chat.coding}
        agentName={agentName}
        agentStatus={chat.agentStatus}
        sessionId={sessionId}
        title={chat.title}
        workspaceId={scope.workspace.id}
        workspacePath={`/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}`}
      />
    </div>
  )
}
