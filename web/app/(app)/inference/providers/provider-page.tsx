import { RequestError } from "@/components/request-error"
import { Suspense } from "react"
import { AdministrationPageHeader, type AdministrationPageScope } from "@/components/administration"
import { listInferenceProvidersPageCachedQuery } from "@/data/inference-provider.queries"
import { NewInferenceProviderButton } from "./new-provider-button"
import { InferenceProviderTable } from "./provider-table"
import type { ResourceCapabilities } from "@/lib/gateway/client"
import type { InferenceProviderActionScope } from "@/data/inference-provider.actions"
import { resourceLabels } from "@/lib/resource-labels"

export default function InferenceProvidersPage({
  capabilities,
  pageToken,
  pageScope,
  scope,
}: {
  capabilities: ResourceCapabilities
  pageToken?: string
  pageScope: AdministrationPageScope
  scope: InferenceProviderActionScope
}) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader
        actions={capabilities.create ? <NewInferenceProviderButton scope={scope} /> : undefined}
        scope={pageScope}
        title={resourceLabels.inference.collection}
      />
      <Suspense fallback={<InferenceProviderTable canCreate={capabilities.create} scope={scope} />}>
        <Providers canCreate={capabilities.create} pageToken={pageToken} scope={scope} />
      </Suspense>
    </div>
  )
}

async function Providers({
  canCreate,
  pageToken,
  scope,
}: {
  canCreate: boolean
  pageToken?: string
  scope: InferenceProviderActionScope
}) {
  const result = await listInferenceProvidersPageCachedQuery(
    { limit: 50, page_token: pageToken },
    scope.workspaceId
  )
  if (result.error) {
    return <RequestError title="Could not load model providers" error={result.error} />
  }
  return <InferenceProviderTable canCreate={canCreate} page={result} scope={scope} />
}
