import { RequestError } from "@/components/request-error"
import { missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import type { Metadata } from "next"
import Link from "next/link"
import { Activity, MessageCircle, MoreHorizontal } from "lucide-react"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
} from "@/components/administration"
import { RouteTabs, type RouteTab } from "@/components/route-tabs"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { getWorkspaceAgent } from "@/data/agent.queries"
import type { WorkspacePath } from "@/data/types"
import { resolveWorkspace } from "@/data/workspaces"

export async function generateMetadata({
  params,
}: LayoutProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/agents/[agentName]">): Promise<Metadata> {
  const { agentName } = await params
  return {
    title: {
      default: agentName,
      template: `${agentName} - %s | AgentZ`,
    },
  }
}

export default function WorkspaceAgentLayout({
  children,
  params,
}: LayoutProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/agents/[agentName]">) {
  return (
    <div className="flex min-w-0 flex-col gap-6">
      <Suspense
        fallback={
          <AdministrationPageHeaderSkeleton
            actions={<Skeleton className="size-8 rounded-lg" />}
            breadcrumb
            tabs={<Skeleton className="h-8 w-72 max-w-full rounded-lg" />}
          />
        }
      >
        <Header params={params} />
      </Suspense>
      {children}
    </div>
  )
}

async function Header({
  params,
}: Pick<LayoutProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/agents/[agentName]">, "params">) {
  const { orgSlug, workspaceSlug, agentName } = await params
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind === "error")
    return <RequestError title="Could not load this workspace" error={scope.error} />
  if (scope.kind !== "ready") return missingRoute()

  const workspacePath: WorkspacePath = `/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}`
  const parents = [
    { href: workspacePath, label: scope.workspace.name },
    { href: `${workspacePath}/agents` as const, label: "Agents" },
  ]
  const result = await getWorkspaceAgent(scope.workspace.id, agentName)
  // The page body reports a failed lookup, so the header shows only what it knows.
  if (result?.error) return <AdministrationPageHeader parents={parents} title={agentName} />
  const agent = result?.data
  if (!agent) return missingRoute()

  const root = `${workspacePath}/agents/${encodeURIComponent(agentName)}` as const
  const tabs: RouteTab<`${typeof root}${"" | "/ownership" | "/sharing" | "/tools" | "/compute" | "/connect"}`>[] =
    [{ href: root, label: "Summary" }]
  if (agent.capabilities.manage_ownership) {
    tabs.push({ href: `${root}/ownership`, label: "Ownership" })
  }
  if (agent.capabilities.share) {
    tabs.push({ href: `${root}/sharing`, label: "Sharing" })
  }
  if (agent.capabilities.use) {
    tabs.push({ href: `${root}/tools`, label: "Tools" })
    if (agent.capabilities.compute) tabs.push({ href: `${root}/compute`, label: "Compute" })
    tabs.push({ href: `${root}/connect`, label: "Connect" })
  }
  const canViewTraces = scope.workspace.capabilities.observability.read

  return (
    <AdministrationPageHeader
      actions={
        agent.capabilities.use || canViewTraces ? (
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button aria-label="Agent actions" size="icon" variant="ghost">
                <MoreHorizontal aria-hidden="true" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              {agent.capabilities.use ? (
                <DropdownMenuItem asChild>
                  <Link
                    href={`${workspacePath}/sessions/new?agent=${encodeURIComponent(agentName)}`}
                  >
                    <MessageCircle aria-hidden="true" />
                    New chat
                  </Link>
                </DropdownMenuItem>
              ) : null}
              {canViewTraces ? (
                <DropdownMenuItem asChild>
                  <Link
                    href={`${workspacePath}/lens/traces?agent_name=${encodeURIComponent(agentName)}`}
                  >
                    <Activity aria-hidden="true" />
                    View traces
                  </Link>
                </DropdownMenuItem>
              ) : null}
            </DropdownMenuContent>
          </DropdownMenu>
        ) : undefined
      }
      parents={parents}
      tabs={<RouteTabs label="Agent settings" tabs={tabs} />}
      title={agent.name}
    />
  )
}
