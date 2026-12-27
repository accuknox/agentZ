import { ScopedResourcePage, type ScopeParams } from "@/components/scoped-resource-page"
import type { UrlObject } from "node:url"
import { Suspense } from "react"
import type { SandboxActionScope } from "./actions"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { listMcpConnectionsCachedQuery } from "@/data/mcp.queries"
import { defaultSandboxPackages } from "./defaults"
import { listSkills, listGuardrailPolicies, getGuardrailSettings } from "@/lib/gateway/client"
import { listInferenceProvidersCachedQuery } from "@/data/inference-provider.queries"
import { listInferencePoolsCachedQuery } from "@/data/inference-pool.queries"
import { SandboxWizard, SandboxWizardSkeleton } from "./wizard"
import { findSandbox } from "@/data/sandbox.queries"
import { serverCall } from "@/data/gateway"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import type { Metadata } from "next"
type Props = { scope: SandboxActionScope; providersHref: UrlObject }
type UpdateParams = { params: Promise<{ name: string }> }
export async function generateMetadata({ params }: UpdateParams): Promise<Metadata> {
  return { title: `Edit Sandbox: ${(await params).name}` }
}
async function SandboxEditorPage({
  params,
  ...props
}: Props & { params: Promise<{ name?: string }> }) {
  const { name } = await params
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-6 pb-4 sm:pb-6">
      <AdministrationPageHeader title={name ? "Update sandbox" : "New sandbox"} />
      <Suspense fallback={<SandboxWizardSkeleton mode={name ? "update" : "create"} />}>
        <SandboxEditor {...props} name={name} />
      </Suspense>
    </div>
  )
}
async function SandboxEditor({ scope, providersHref, name }: Props & { name?: string }) {
  const { workspaceId, organizationId, installationId } = scope
  const call = serverCall(workspaceId, organizationId, installationId)
  const [existing, result, skills, providers, pools, policies, guardrailSettings] =
    await Promise.all([
      name ? findSandbox(name, scope) : undefined,
      listMcpConnectionsCachedQuery(
        { limit: 50, sort_by: "created_at", sort_order: "desc" },
        workspaceId,
        organizationId,
        installationId
      ),
      listSkills({
        ...call,
        query: { limit: 50, sort_by: "name", sort_order: "asc" },
      }),
      listInferenceProvidersCachedQuery(workspaceId, organizationId, installationId),
      workspaceId
        ? listInferencePoolsCachedQuery(workspaceId, organizationId)
        : Promise.resolve({ pools: [], error: undefined }),
      listGuardrailPolicies(call),
      // The organization baseline applies only to hosted workspaces.
      installationId
        ? { data: { mandatoryPolicies: [] }, error: undefined }
        : getGuardrailSettings(call),
    ])

  if (existing?.error)
    return (
      <AdministrationState
        kind="failed"
        title="Failed to load sandbox"
        description={existing.error.message}
      />
    )
  // A sandbox can still be saved without the policies its cluster is too old to list.
  const policiesUnsupported = scope.privateHosts && policies.error?.code === "cluster_incompatible"
  if ((policies.error && !policiesUnsupported) || guardrailSettings.error)
    return (
      <AdministrationState
        description={
          policies.error?.message ??
          guardrailSettings.error?.message ??
          "Guardrail configuration is unavailable."
        }
        kind="failed"
        title="Could not load protection settings"
      />
    )

  const sandbox = existing?.sandbox
  if (name && !sandbox) return missingRoute()
  if (sandbox && !sandbox.can_modify) return <AdministrationState kind="forbidden" />
  const mcpConnectionRefs = sandbox?.mcp_connection_refs.map((ref) => ({
    ...ref,
    tools: (ref.tools ?? []).map((tool) => ({
      name: tool.name,
      requireConsent: tool.require_consent,
    })),
  }))
  const initial = sandbox
    ? {
        environment: sandbox.environment,
        initialName: sandbox.name,
        initialPackages: sandbox.packages ?? [],
        initialGuardrails: sandbox.guardrails,
        initialAllowedHosts: sandbox.allowed_hosts ?? [],
        initialMcpConnectionRefs: mcpConnectionRefs,
        initialSkills: sandbox.skills,
        initialInference: sandbox.inference,
      }
    : { initialPackages: [...defaultSandboxPackages] }
  return (
    <>
      {sandbox && <RememberRoute />}
      <SandboxWizard
        key={JSON.stringify([organizationId, workspaceId, installationId, name])}
        {...initial}
        mode={sandbox ? "update" : "create"}
        guardrailPolicies={policies.data?.items ?? []}
        guardrailSettings={guardrailSettings.data}
        providersHref={providersHref}
        scope={{ ...scope, revision: sandbox?.revision }}
        immutableSkills={skills.data?.skills ?? []}
        immutableSkillsNextPageToken={skills.data?.next_page_token ?? ""}
        inferenceProviders={providers.providers ?? []}
        inferencePools={pools.pools ?? []}
        mcpConnections={result.mcpConnections ?? []}
        mcpConnectionsNextPageToken={result.nextPageToken ?? ""}
      />
    </>
  )
}

type EditorRouteProps = {
  params: ScopeParams
  searchParams: Promise<Record<string, string | string[] | undefined>>
}

export function NewSandboxRoute(props: EditorRouteProps) {
  return <SandboxEditorRoute {...props} update={false} />
}

export function UpdateSandboxRoute(props: EditorRouteProps) {
  return <SandboxEditorRoute {...props} update />
}

function SandboxEditorRoute({
  params,
  searchParams,
  update,
}: EditorRouteProps & { update: boolean }) {
  return (
    <ScopedResourcePage
      params={params}
      searchParams={searchParams}
      resource="sandboxes"
      fallback={
        <div className="flex min-h-0 flex-1 flex-col gap-6 pb-4 sm:pb-6">
          <AdministrationPageHeader title={update ? "Update sandbox" : "New sandbox"} />
          <SandboxWizardSkeleton mode={update ? "update" : "create"} />
        </div>
      }
      require={update ? "read" : "create"}
      title={update ? "Update sandbox" : "New sandbox"}
    >
      {(scope) => (
        <>
          {update ? null : <RememberRoute />}
          <SandboxEditorPage
            scope={{
              basePath: `${scope.basePath}/sandboxes`,
              workspaceId: scope.workspaceId,
              organizationId: scope.organizationId,
              installationId: scope.workspaceId ? undefined : scope.cluster?.id,
              privateHosts: scope.cluster !== undefined,
            }}
            params={params}
            providersHref={{
              pathname: `${scope.basePath}/inference/providers`,
              query:
                scope.cluster && !scope.workspaceId ? { cluster: scope.cluster.id } : undefined,
            }}
          />
        </>
      )}
    </ScopedResourcePage>
  )
}
