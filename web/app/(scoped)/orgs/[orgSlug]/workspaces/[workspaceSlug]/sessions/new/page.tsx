import { RememberRoute, missingRoute } from "@/data/route-memory"
import { randomInt } from "node:crypto"
import type { Metadata } from "next"
import { Suspense } from "react"
import { redirect } from "next/navigation"
import { Projects, ProjectPicker } from "@/features/coding/projects"
import { CodingChat } from "@/features/coding/chat"
import { ChatFrame, ChatShell, ChatSkeleton } from "@/features/chat/chat-shell"
import { AdministrationState } from "@/components/administration"
import { Button } from "@/components/ui/button"
import Link from "next/link"
import { listAllAgentsCachedQuery } from "@/data/agent.queries"
import { resolveWorkspace } from "@/data/workspaces"
import { getAuthSession } from "@/lib/auth"
import {
  getCodingProject,
  listCodingProjects,
  getChatSessionPreference,
} from "@/lib/gateway/client"
import { serverCall } from "@/data/gateway"
import { RequestError } from "@/components/request-error"
import { searchParamStringSchema } from "@/lib/search-params"

export const metadata: Metadata = {
  title: { absolute: "New chat | AgentZ" },
}

type Props = PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/sessions/new">

export default function NewChatPage(props: Props) {
  return (
    <Suspense fallback={<ChatSkeleton draft />}>
      <NewSessionContent {...props} />
    </Suspense>
  )
}

async function NewSessionContent({ params, searchParams }: Props) {
  const [scope, search, authSession] = await Promise.all([
    params.then(({ orgSlug, workspaceSlug }) => resolveWorkspace(orgSlug, workspaceSlug)),
    searchParams,
    getAuthSession(),
  ])
  const query = {
    agent: searchParamStringSchema.parse(search.agent),
    project: searchParamStringSchema.parse(search.project),
  }
  if (scope.kind === "error")
    return (
      <ChatFrame>
        <RequestError title="Could not load this workspace" error={scope.error} />
      </ChatFrame>
    )
  if (scope.kind !== "ready") return missingRoute()

  const [agentsResult, preference] = await Promise.all([
    listAllAgentsCachedQuery(scope.workspace.id),
    getChatSessionPreference(serverCall(scope.workspace.id)),
  ])
  if (agentsResult.error || preference.error) {
    return (
      <ChatFrame>
        <RequestError
          title="Could not prepare a new conversation"
          error={agentsResult.error ?? preference.error}
        />
      </ChatFrame>
    )
  }
  const agents = agentsResult.agents.filter((agent) => agent.capabilities.use)
  const selected =
    agents.find((agent) => agent.name === query.agent) ??
    agents.find((agent) => agent.name === preference.data.last_agent_name) ??
    agents[0]
  const workspacePath =
    `/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}` as const
  if (!selected) {
    const author = scope.workspace.capabilities.agents.author
    return (
      <ChatFrame>
        <RememberRoute />
        <div className="my-auto">
          <AdministrationState
            kind="empty"
            title={author ? "Set up your first chat" : "No agent is available for chat"}
            description={
              author
                ? "Create an agent and choose its sandbox, then start a conversation from the agent list."
                : "Ask a workspace administrator for access to an agent."
            }
            actions={
              author ? (
                <Button asChild>
                  <Link href={`${workspacePath}/agents`}>Go to Agents</Link>
                </Button>
              ) : undefined
            }
          />
        </div>
      </ChatFrame>
    )
  }
  const firstName =
    authSession?.session.user.name?.trim().split(/\s+/, 1)[0] ||
    authSession?.session.user.email.split("@")[0]?.trim() ||
    undefined

  const chatAgents = agents.map(({ name, appearance, status }) => ({ name, appearance, status }))
  if (scope.workspace.type === "coding") {
    if (!query.project) {
      const projects = await listCodingProjects({
        ...serverCall(scope.workspace.id),
      })
      if (projects.error)
        return <RequestError title="Could not load projects" error={projects.error} />
      if (projects.data.length === 1 && projects.data[0]) {
        const next = new URLSearchParams({ project: projects.data[0].id })
        if (query.agent) next.set("agent", query.agent)
        redirect(`${workspacePath}/sessions/new?${next}`)
      }
      if (projects.data.length === 0)
        return (
          <>
            <RememberRoute />
            <Projects
              projects={[]}
              agentNames={agents.map((agent) => agent.name)}
              workspaceId={scope.workspace.id}
              workspacePath={workspacePath}
            />
          </>
        )
      return (
        <>
          <RememberRoute />
          <ProjectPicker projects={projects.data} workspacePath={workspacePath} />
        </>
      )
    }
    const project = await getCodingProject({
      ...serverCall(scope.workspace.id),
      path: { projectId: query.project },
    })
    if (project.response?.status === 404) return missingRoute()
    if (project.error)
      return <RequestError title="Could not load this project" error={project.error} />
    return (
      <>
        <RememberRoute />
        <CodingChat
          key={project.data.project.id}
          project={project.data.project}
          greetingIndex={randomInt(5)}
          initialAgents={chatAgents}
          chatPreferences={preference.data}
          workspaceId={scope.workspace.id}
          workspacePath={workspacePath}
        />
      </>
    )
  }
  return (
    <div className="relative flex h-full min-h-0 flex-1 flex-col overflow-hidden">
      <RememberRoute />
      <ChatShell
        agentName={selected.name}
        initialAgents={chatAgents}
        chatPreferences={preference.data}
        firstName={firstName}
        greetingIndex={randomInt(10)}
        title="New chat"
        workspaceId={scope.workspace.id}
        workspacePath={workspacePath}
      />
    </div>
  )
}
