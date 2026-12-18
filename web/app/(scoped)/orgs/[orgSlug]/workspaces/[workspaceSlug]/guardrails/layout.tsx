import { Suspense } from "react"
import { GuardrailsHeader, GuardrailsHeaderSkeleton } from "@/features/guardrails/guardrails-layout"
import { resolveWorkspace } from "@/data/workspaces"

export const metadata = { title: "Guardrails" }

export default function WorkspaceGuardrailsLayout(
  props: LayoutProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/guardrails">
) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <Suspense fallback={<GuardrailsHeaderSkeleton workspace />}>
        <WorkspaceGuardrails {...props} />
      </Suspense>
      {props.children}
    </div>
  )
}

async function WorkspaceGuardrails(
  props: LayoutProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/guardrails">
) {
  const { params } = props

  const { orgSlug, workspaceSlug } = await params
  const result = await resolveWorkspace(orgSlug, workspaceSlug)
  if (result.kind !== "ready") return null
  const capabilities = result.workspace.capabilities
  return (
    <GuardrailsHeader
      basePath={`/orgs/${orgSlug}/workspaces/${workspaceSlug}/guardrails`}
      canAdminister={result.scope.organization.superadmin || capabilities.administer}
      connectionCapabilities={capabilities.guardrail_connections}
      eventCapabilities={capabilities.guardrail_events}
      pageScope={{
        kind: "workspace",
        organizationName: result.scope.organization.name,
        workspaceName: result.workspace.name,
      }}
      policyCapabilities={capabilities.guardrail_policies}
      workspaceId={result.workspace.id}
    />
  )
}
