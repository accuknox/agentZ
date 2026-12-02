import { RequestError } from "@/components/request-error"
import { Suspense } from "react"
import { connection } from "next/server"
import { RememberRoute } from "@/data/route-memory"
import { AdministrationState } from "@/components/administration"
import { GuardrailsPage } from "@/app/(app)/guardrails/guardrails-page"
import { getWorkspaceScope } from "@/data/workspaces"

type Props = PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/guardrails/[[...view]]">

// Tab switches show the section's own body fallback once the scope resolves.
export default function WorkspaceGuardrailsPage(props: Props) {
  return (
    <Suspense>
      <WorkspaceGuardrails {...props} />
    </Suspense>
  )
}

async function WorkspaceGuardrails({ params, searchParams }: Props) {
  await connection()
  const { orgSlug, workspaceSlug, view } = await params
  const result = await getWorkspaceScope(orgSlug, workspaceSlug)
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
        searchParams={await searchParams}
        view={view ?? []}
        workspaceId={result.workspace.id}
      />
    </>
  )
}
