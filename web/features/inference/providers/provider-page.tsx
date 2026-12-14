import { RequestError } from "@/components/request-error"
import { Suspense } from "react"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
  type AdministrationPageScope,
} from "@/components/administration"
import { Plus } from "lucide-react"
import { Button } from "@/components/ui/button"
import { listInferenceProvidersPageCachedQuery } from "@/data/inference-provider.queries"
import { NewInferenceProviderButton } from "./new-provider-button"
import { InferenceProviderTable } from "./provider-table"
import type { ResourceCapabilities } from "@/lib/gateway/client"
import type { InferenceProviderActionScope } from "@/features/inference/providers/actions"
import { resourceLabels } from "@/lib/resource-labels"
import { ScopedResourcePage, type ScopeParams } from "@/components/scoped-resource-page"
import { RememberRoute } from "@/data/route-memory"
import { searchParamStringSchema, type SearchParamStringInput } from "@/lib/search-params"

type PageSearchParams = Promise<{ page_token?: SearchParamStringInput }>

export function InferenceProvidersRoute({
  params,
  searchParams,
}: {
  params: ScopeParams
  searchParams: PageSearchParams
}) {
  return (
    <ScopedResourcePage
      params={params}
      fallback={
        <div className="flex min-w-0 flex-1 flex-col gap-6">
          <AdministrationPageHeaderSkeleton
            actions={
              <Button disabled>
                <Plus />
                {resourceLabels.inference.action}
              </Button>
            }
            scope
            title={resourceLabels.inference.collection}
          />
          <InferenceProviderTable canCreate={false} scope={{}} />
        </div>
      }
      resource="inference_providers"
      title={resourceLabels.inference.collection}
    >
      {(scope) => (
        <>
          <RememberRoute />
          <InferenceProvidersPage
            capabilities={scope.capabilities}
            pageScope={scope.pageScope}
            scope={{ workspaceId: scope.workspaceId }}
            searchParams={searchParams}
          />
        </>
      )}
    </ScopedResourcePage>
  )
}

function InferenceProvidersPage({
  capabilities,
  pageScope,
  scope,
  searchParams,
}: {
  capabilities: ResourceCapabilities
  searchParams: PageSearchParams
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
        <Providers canCreate={capabilities.create} scope={scope} searchParams={searchParams} />
      </Suspense>
    </div>
  )
}

async function Providers({
  canCreate,
  scope,
  searchParams,
}: {
  canCreate: boolean
  scope: InferenceProviderActionScope
  searchParams: PageSearchParams
}) {
  const pageToken = searchParamStringSchema.parse((await searchParams).page_token)
  const result = await listInferenceProvidersPageCachedQuery(
    { limit: 50, page_token: pageToken },
    scope.workspaceId
  )
  if (result.error) {
    return <RequestError title="Could not load model providers" error={result.error} />
  }
  return <InferenceProviderTable canCreate={canCreate} page={result} scope={scope} />
}
