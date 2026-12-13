import { RequestError } from "@/components/request-error"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  RelativeDateTime,
  TableRow,
} from "@/components/ui/table"
import { UserIdentity } from "@/components/ui/avatar"
import { AgentIdentitySkeleton } from "@/features/agents/agent-identity-skeleton"
import { Skeleton } from "@/components/ui/skeleton"
import { getWorkspaceAgentDetail } from "@/data/agent.queries"
import { resolveWorkspace } from "@/data/workspaces"

export const metadata = { title: "Summary" }

export default function WorkspaceAgentPage(
  props: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/agents/[agentName]">
) {
  return (
    <Suspense
      fallback={
        <div role="status" aria-label="Loading agent" className="flex min-w-0 flex-col gap-6">
          <section className="min-w-0 space-y-3">
            <h2 className="px-4 text-lg font-medium md:px-6">Runtime configuration</h2>
            <div className="w-full min-w-0 border-b">
              <Table aria-hidden>
                <TableBody>
                  {["Sandbox", "Memory", "Created", "Modified", "Last activity"].map((label) => (
                    <SummaryRow key={label} label={label}>
                      {label === "Sandbox" ? <Skeleton className="h-4 w-16" /> : null}
                      <Skeleton className="h-4 w-24" />
                    </SummaryRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          </section>
          <section className="min-w-0 space-y-3" aria-hidden>
            <h2 className="px-4 text-lg font-medium md:px-6">Access</h2>
            <div className="w-full min-w-0 border-b">
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>Source</TableHead>
                    <TableHead>Principal</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {["Owner", "Creator"].map((label) => (
                    <TableRow key={label}>
                      <TableCell>{label}</TableCell>
                      <TableCell>
                        <AgentIdentitySkeleton />
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          </section>
        </div>
      }
    >
      <WorkspaceAgentContent {...props} />
    </Suspense>
  )
}

async function WorkspaceAgentContent({
  params,
}: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/agents/[agentName]">) {
  const { orgSlug, workspaceSlug, agentName } = await params
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind === "error")
    return <RequestError title="Could not load this workspace" error={scope.error} />
  if (scope.kind !== "ready") {
    return missingRoute()
  }

  const result = await getWorkspaceAgentDetail(scope.workspace.id, agentName)
  if (result?.error)
    return <RequestError title="Could not load agent details" error={result.error} />
  const detail = result?.data
  if (!detail) {
    return missingRoute()
  }

  return (
    <div className="flex min-w-0 flex-col gap-6">
      <RememberRoute />
      <section className="min-w-0 space-y-3">
        <h2 className="px-4 text-lg font-medium md:px-6">Runtime configuration</h2>
        <div className="w-full min-w-0 border-b">
          <Table aria-label={`${detail.agent.name} configuration`}>
            <TableBody>
              <SummaryRow label="Sandbox">
                <span className="text-muted-foreground">{detail.agent.sandbox.scope}</span>
                <span>{detail.agent.sandbox.name}</span>
              </SummaryRow>
              {scope.workspace.type !== "coding" && (
                <SummaryRow label="Memory">
                  {detail.agent.memory.enabled ? "Enabled" : "Disabled"}
                </SummaryRow>
              )}
              <SummaryRow label="Created">
                <RelativeDateTime value={detail.agent.created_at} />
              </SummaryRow>
              <SummaryRow label="Modified">
                <RelativeDateTime value={detail.agent.modified_at} />
              </SummaryRow>
              <SummaryRow label="Last activity">
                <RelativeDateTime value={detail.agent.last_activity} />
              </SummaryRow>
            </TableBody>
          </Table>
        </div>
      </section>
      {detail.agent.capabilities.share || detail.agent.capabilities.manage_ownership ? (
        <section className="min-w-0 space-y-3">
          <h2 className="px-4 text-lg font-medium md:px-6">Access</h2>
          <div className="w-full min-w-0 border-b">
            <Table aria-label={`${detail.agent.name} access summary`}>
              <TableHeader>
                <TableRow>
                  <TableHead>Source</TableHead>
                  <TableHead>Principal</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                <TableRow>
                  <TableCell>Owner</TableCell>
                  <TableCell>
                    <UserIdentity
                      email={detail.ownerTarget?.email}
                      image={detail.ownerTarget?.image}
                      name={detail.ownerLabel}
                    />
                  </TableCell>
                </TableRow>
                <TableRow>
                  <TableCell>Creator</TableCell>
                  <TableCell>
                    <UserIdentity
                      email={detail.creatorTarget?.email}
                      image={detail.creatorTarget?.image}
                      name={detail.creatorLabel}
                    />
                  </TableCell>
                </TableRow>
              </TableBody>
            </Table>
          </div>
        </section>
      ) : null}
    </div>
  )
}

function SummaryRow({ children, label }: { children: React.ReactNode; label: string }) {
  return (
    <TableRow>
      <TableCell className="w-40 text-muted-foreground">{label}</TableCell>
      <TableCell>
        <span className="flex flex-wrap items-center gap-2 break-words">{children}</span>
      </TableCell>
    </TableRow>
  )
}
