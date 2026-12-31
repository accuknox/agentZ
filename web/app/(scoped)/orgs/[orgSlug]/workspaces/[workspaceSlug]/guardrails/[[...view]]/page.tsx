import { GuardrailsSkeleton } from "@/features/guardrails/guardrails-skeleton"
import { RequestError } from "@/components/request-error"
import { Suspense } from "react"
import { RememberRoute } from "@/data/route-memory"
import { AdministrationState } from "@/components/administration"
import { GuardrailsPage } from "@/features/guardrails/guardrails-page"
import { resolveWorkspace } from "@/data/workspaces"

type Props = PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/guardrails/[[...view]]">

export default function WorkspaceGuardrailsPage(props: Props) {
  return (
    <Suspense fallback={<GuardrailsSkeleton />}>
      <WorkspaceGuardrails {...props} />
    </Suspense>
  )
}

async function WorkspaceGuardrails({ params, searchParams }: Props) {
  const [{ orgSlug, workspaceSlug, view }, query] = await Promise.all([params, searchParams])
  const result = await resolveWorkspace(orgSlug, workspaceSlug)
  if (result.kind === "error")
    return <RequestError title="Could not load this workspace" error={result.error} />
  if (result.kind !== "ready") return <AdministrationState kind="forbidden" />
  const capabilities = result.workspace.capabilities
  return (
    <>
      <RememberRoute />
      <GuardrailsPage
        orgSlug={orgSlug}
        basePath={`/orgs/${orgSlug}/workspaces/${workspaceSlug}/guardrails`}
        canAdminister={result.scope.organization.superadmin || capabilities.administer}
        connectionCapabilities={capabilities.guardrail_connections}
        eventCapabilities={capabilities.guardrail_events}
        policyCapabilities={capabilities.guardrail_policies}
        searchParams={query}
        view={view ?? []}
        workspaceId={result.workspace.id}
        organizationId={result.scope.organization.id}
        cluster={
          result.workspace.installation_id
            ? { id: result.workspace.installation_id, name: result.workspace.placement }
            : undefined
        }
      />
    </>
  )
}
