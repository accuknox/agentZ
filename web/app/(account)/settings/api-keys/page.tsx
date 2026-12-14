import { getAuthSession } from "@/lib/auth"
import type { Metadata } from "next"
import { cache, Suspense } from "react"
import { AdministrationPageHeader } from "@/components/administration"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { listAgentsCachedQuery } from "@/data/agent.queries"
import { createAPIKeyFormAction, deleteUserAPIKeyFormAction } from "@/features/api-keys/actions"
import { listUserAPIKeysCachedQuery } from "@/data/api-key.queries"
import { getOrganizationSession } from "@/data/organizations"
import { listWorkflowSummariesCachedQuery } from "@/data/workflow.queries"
import { getWorkspaceDirectory } from "@/data/workspaces"
import { APIKeysTable } from "@/features/api-keys/table"
import { APIKeyWorkspaceMenu, CreateAPIKeyDialog } from "@/features/api-keys/api-key-menu"
import { Info } from "lucide-react"

export const metadata: Metadata = { title: "API keys" }

export default function APIKeysPage({ searchParams }: PageProps<"/settings/api-keys">) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader
        actions={
          <Suspense fallback={<APIKeyWorkspaceMenu workspaces={[]} />}>
            <NewAPIKey searchParams={searchParams} />
          </Suspense>
        }
        title="API keys"
      />
      <Suspense>
        <Eligibility />
      </Suspense>
      <Suspense
        fallback={
          <APIKeysTable
            canDelete
            deleteAPIKeyAction={deleteUserAPIKeyFormAction}
            keys={[]}
            loading
          />
        }
      >
        <PersonalAPIKeys />
      </Suspense>
    </div>
  )
}

const eligibleWorkspaces = cache(async () => {
  const session = await getOrganizationSession()
  const organization = session?.organizations.find(
    (item) => item.id === session.activeOrganizationId
  )
  if (!organization) return []
  const result = await getWorkspaceDirectory(organization.slug)
  if (!result.directory) return []
  const ready = result.directory.workspaces.filter((workspace) => workspace.state === "ready")
  const eligible = await Promise.all(
    ready.map(async (workspace) => ({
      workspace,
      agents: await listAgentsCachedQuery(undefined, workspace.id),
    }))
  )
  return eligible
    .filter(({ agents }) => !agents.error && agents.agents.length > 0)
    .map(({ workspace }) => workspace)
})

async function NewAPIKey({ searchParams }: Pick<PageProps<"/settings/api-keys">, "searchParams">) {
  const [{ create }, workspaces] = await Promise.all([searchParams, eligibleWorkspaces()])
  const selected = workspaces.find((workspace) => workspace.id === create)

  return (
    <>
      <APIKeyWorkspaceMenu workspaces={workspaces} />
      {selected ? (
        <Suspense fallback={null}>
          <CreateDialog workspace={selected} />
        </Suspense>
      ) : null}
    </>
  )
}

async function Eligibility() {
  if ((await eligibleWorkspaces()).length) return null

  return (
    <div className="px-4 md:px-6">
      <Alert variant="info">
        <Info aria-hidden="true" />
        <AlertTitle>No eligible Workspaces</AlertTitle>
        <AlertDescription>
          To create an API key, choose a ready Workspace that has at least one Agent.
        </AlertDescription>
      </Alert>
    </div>
  )
}

async function CreateDialog({ workspace }: { workspace: { id: string; name: string } }) {
  const agents = await listAgentsCachedQuery(undefined, workspace.id)
  if (agents.error || !agents.agents.length) return null
  const workflowsByAgent = await Promise.all(
    agents.agents.map(async (agent) => {
      const result = await listWorkflowSummariesCachedQuery(agent.name, workspace.id)
      return { agentName: agent.name, workflows: result.error ? [] : result.summaries }
    })
  )

  return (
    <CreateAPIKeyDialog
      agents={agents.agents}
      createAPIKeyAction={createAPIKeyFormAction.bind(null, { workspaceId: workspace.id })}
      workflowsByAgent={workflowsByAgent}
      workspaceName={workspace.name}
    />
  )
}

async function PersonalAPIKeys() {
  if (!(await getAuthSession())) return null
  const keys = await listUserAPIKeysCachedQuery()
  return <APIKeysTable canDelete deleteAPIKeyAction={deleteUserAPIKeyFormAction} keys={keys} />
}
