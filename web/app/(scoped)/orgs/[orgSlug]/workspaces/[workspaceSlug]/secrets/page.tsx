import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import { Suspense, type ComponentProps, type ReactNode } from "react"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import * as z from "zod"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { resolvePageSelection } from "@/data/page-selection"
import { RememberPageSelection } from "@/components/page-selection"
import {
  cancelSecretAction,
  deleteSecretFormAction,
  prepareSecretAction,
  putSecretFormAction,
  saveLoginAction,
  startOAuthSecretAction,
  submitSecretAction,
} from "@/features/secrets/actions"
import { listSecretsCachedQuery } from "@/data/secret.queries"
import { listAgentsCachedQuery } from "@/data/agent.queries"
import { resolveWorkspace } from "@/data/workspaces"
import { SecretsFilters, SecretsFiltersSkeleton } from "@/features/secrets/secrets-filters"
import { NewSecretButton } from "@/features/secrets/new-secret-button"
import { SecretTable, SecretTableSkeleton } from "@/features/secrets/secret-table"
import { Skeleton } from "@/components/ui/skeleton"
import { searchParamStringSchema } from "@/lib/search-params"
import type { ListSecretsData } from "@/lib/gateway/client"

export const metadata: Metadata = {
  title: "Secrets",
}

const secretsSearchParamsSchema = z.object({
  page_token: searchParamStringSchema,
  agent_name: searchParamStringSchema,
  sort_by: searchParamStringSchema.pipe(z.enum(["key", "created_at"]).default("key")),
  sort_order: searchParamStringSchema.pipe(z.enum(["asc", "desc"]).default("asc")),
})

type Content = { body: ReactNode; actions?: ReactNode }

export default function SecretsPage(
  props: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/secrets">
) {
  const content = loadSecrets(props)
  return (
    <div className="flex min-w-0 flex-1 flex-col">
      <AdministrationPageHeader
        actions={
          <Suspense fallback={<Skeleton className="h-8 w-28" />}>
            <Actions content={content} />
          </Suspense>
        }
        title="Secrets"
      />
      <Suspense
        fallback={
          <>
            <SecretsFiltersSkeleton />
            <SecretTableSkeleton />
          </>
        }
      >
        <Body content={content} />
      </Suspense>
    </div>
  )
}

async function Actions({ content }: { content: Promise<Content> }) {
  return (await content).actions
}

async function Body({ content }: { content: Promise<Content> }) {
  return (await content).body
}

async function loadSecrets({
  params,
  searchParams,
}: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/secrets">): Promise<Content> {
  const [{ orgSlug, workspaceSlug }, search] = await Promise.all([params, searchParams])
  const workspace = await resolveWorkspace(orgSlug, workspaceSlug)
  if (workspace.kind === "error")
    return {
      body: (
        <div className="mt-6">
          <RequestError title="Could not load this workspace" error={workspace.error} />
        </div>
      ),
    }
  if (workspace.kind !== "ready") {
    notFound()
  }
  const parsed = secretsSearchParamsSchema.parse(search)
  const state = await resolvePageSelection(workspace, "secrets", parsed)
  if (state.error) {
    return {
      body: (
        <div className="mt-6">
          <AdministrationState
            description={state.error.code === "forbidden" ? undefined : state.error.message}
            kind={state.error.code === "forbidden" ? "forbidden" : "failed"}
            title={state.error.code === "forbidden" ? undefined : "Unable to load Agents"}
          />
        </div>
      ),
    }
  }
  const readableAgents = state.agents
  const firstReadableAgent = readableAgents[0]
  if (!firstReadableAgent) {
    const allAgents = await listAgentsCachedQuery(undefined, workspace.workspace.id)
    return {
      body: (
        <div className="mt-6">
          <RememberPageSelection {...state} />
          {!allAgents.error && allAgents.agents.length === 0 ? (
            <AdministrationState
              kind="empty"
              title="No agents available"
              description="Secrets belong to an agent. Create an agent first."
            />
          ) : (
            <AdministrationState kind="forbidden" />
          )}
        </div>
      ),
    }
  }
  const selectedAgent =
    readableAgents.find((agent) => agent.name === state.selected.agent_name) ?? firstReadableAgent
  const writableAgent =
    readableAgents.find(
      (agent) => agent.name === state.selected.agent_name && agent.capabilities.write_secrets
    ) ?? readableAgents.find((agent) => agent.capabilities.write_secrets)
  const actionScope = {
    basePath: `/orgs/${workspace.scope.organization.slug}/workspaces/${workspace.workspace.slug}`,
    workspaceId: workspace.workspace.id,
  }

  const sealing = workspace.workspace.installation_id
    ? {
        cancelAction: cancelSecretAction.bind(null, actionScope),
        clusterName: workspace.workspace.placement,
        installationId: workspace.workspace.installation_id,
        prepareAction: prepareSecretAction.bind(null, actionScope),
        submitAction: submitSecretAction.bind(null, actionScope),
        workspaceId: workspace.workspace.id,
      }
    : undefined

  const createAction = writableAgent ? (
    <NewSecretButton
      key={writableAgent.name}
      agentName={writableAgent.name}
      browser={writableAgent.browser.enabled}
      putSecretAction={putSecretFormAction.bind(null, actionScope)}
      saveLoginAction={saveLoginAction.bind(null, actionScope)}
      scope={{
        organizationId: workspace.scope.organization.id,
        workspaceId: workspace.workspace.id,
      }}
      sealing={sealing}
      startOAuthAction={startOAuthSecretAction.bind(null, actionScope)}
    />
  ) : undefined
  const table = {
    agentName: selectedAgent.name,
    canCreate: Boolean(writableAgent),
    canDelete: selectedAgent.capabilities.delete_secrets,
    deleteSecretAction: deleteSecretFormAction.bind(null, actionScope),
    saveLoginAction: selectedAgent.capabilities.write_secrets
      ? saveLoginAction.bind(null, actionScope)
      : undefined,
    sealing: selectedAgent.capabilities.write_secrets ? sealing : undefined,
    sortBy: parsed.sort_by,
    sortOrder: parsed.sort_order,
    workspaceId: workspace.workspace.id,
  }

  return {
    actions: createAction,
    body: (
      <>
        <RememberRoute />
        <RememberPageSelection {...state} />
        <SecretsFilters agents={readableAgents} selectedAgentName={selectedAgent.name} />
        <Suspense fallback={<SecretTable {...table} />}>
          <Secrets
            query={{
              limit: 50,
              page_token:
                state.selected.agent_name === state.requested.agent_name
                  ? parsed.page_token
                  : undefined,
              sort_by: parsed.sort_by,
              sort_order: parsed.sort_order,
            }}
            table={table}
          />
        </Suspense>
      </>
    ),
  }
}

async function Secrets({
  query,
  table,
}: {
  query: ListSecretsData["query"]
  table: Omit<ComponentProps<typeof SecretTable>, "page">
}) {
  const result = await listSecretsCachedQuery(table.agentName, table.workspaceId, query)
  if (result.error)
    return result.error.code === "forbidden" ? (
      <AdministrationState kind="forbidden" />
    ) : (
      <RequestError title="Unable to load secrets" error={result.error} />
    )
  return <SecretTable {...table} page={result} />
}
