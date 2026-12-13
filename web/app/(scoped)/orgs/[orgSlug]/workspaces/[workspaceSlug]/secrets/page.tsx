import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import { Suspense, type ComponentProps } from "react"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import * as z from "zod"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
  AdministrationState,
} from "@/components/administration"
import { resolvePageSelection } from "@/data/page-selection"
import { RememberPageSelection } from "@/components/page-selection"
import {
  deleteSecretFormAction,
  putSecretFormAction,
  startOAuthSecretFormAction,
} from "@/features/secrets/actions"
import { listSecretsCachedQuery } from "@/data/secret.queries"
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

export default function SecretsPage(
  props: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/secrets">
) {
  return (
    <Suspense
      fallback={
        <div className="flex min-w-0 flex-1 flex-col">
          <AdministrationPageHeaderSkeleton
            actions={<Skeleton className="h-8 w-28" />}
            title="Secrets"
          />
          <SecretsFiltersSkeleton />
          <SecretTableSkeleton />
        </div>
      }
    >
      <WorkspaceSecrets {...props} />
    </Suspense>
  )
}

async function WorkspaceSecrets({
  params,
  searchParams,
}: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/secrets">) {
  const [{ orgSlug, workspaceSlug }, search] = await Promise.all([params, searchParams])
  const workspace = await resolveWorkspace(orgSlug, workspaceSlug)
  if (workspace.kind === "error")
    return <RequestError title="Could not load this workspace" error={workspace.error} />
  if (workspace.kind !== "ready") {
    notFound()
  }
  const parsed = secretsSearchParamsSchema.parse(search)
  const state = await resolvePageSelection(workspace, "secrets", parsed)
  if (state.error) {
    return (
      <div className="flex min-w-0 flex-1 flex-col gap-6">
        <AdministrationPageHeader title="Secrets" />
        <AdministrationState
          description={state.error.code === "forbidden" ? undefined : state.error.message}
          kind={state.error.code === "forbidden" ? "forbidden" : "failed"}
          title={state.error.code === "forbidden" ? undefined : "Unable to load Agents"}
        />
      </div>
    )
  }
  const readableAgents = state.agents
  const firstReadableAgent = readableAgents[0]
  if (!firstReadableAgent) {
    return (
      <div className="flex min-w-0 flex-1 flex-col gap-6">
        <RememberPageSelection {...state} />
        <AdministrationPageHeader title="Secrets" />
        <AdministrationState kind="forbidden" />
      </div>
    )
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

  const table = {
    agentName: selectedAgent.name,
    canCreate: writableAgent !== undefined,
    canDelete: selectedAgent.capabilities.delete_secrets,
    deleteSecretAction: deleteSecretFormAction.bind(null, actionScope),
    sortBy: parsed.sort_by,
    sortOrder: parsed.sort_order,
    workspaceId: workspace.workspace.id,
  }

  return (
    <div className="flex min-w-0 flex-1 flex-col">
      <RememberRoute />
      <AdministrationPageHeader
        actions={
          writableAgent ? (
            <NewSecretButton
              key={writableAgent.name}
              agentName={writableAgent.name}
              putSecretAction={putSecretFormAction.bind(null, actionScope)}
              startOAuthAction={startOAuthSecretFormAction.bind(null, actionScope)}
            />
          ) : undefined
        }
        title="Secrets"
      />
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
    </div>
  )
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
