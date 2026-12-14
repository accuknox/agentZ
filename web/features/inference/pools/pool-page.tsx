import { Plus } from "lucide-react"
import { Suspense, type ReactNode } from "react"
import { AdministrationPageHeader } from "@/components/administration"
import { RequestError } from "@/components/request-error"
import { Button } from "@/components/ui/button"
import { listInferencePoolsPageCachedQuery } from "@/data/inference-pool.queries"
import { listInferenceProvidersCachedQuery } from "@/data/inference-provider.queries"
import { NewInferencePoolButton } from "./new-pool-button"
import { InferencePoolTable } from "./pool-table"
import type { InferencePoolActionScope } from "@/features/inference/pools/actions"
import type { ResourceCapabilities } from "@/lib/gateway/client"

export default function InferencePoolsPage({
  capabilities,
  pageToken,
  scope,
}: {
  capabilities: ResourceCapabilities
  pageToken?: string
  scope: InferencePoolActionScope
}) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <Suspense fallback={<PoolsSkeleton canCreate={capabilities.create} scope={scope} />}>
        <Pools capabilities={capabilities} pageToken={pageToken} scope={scope} />
      </Suspense>
    </div>
  )
}

/** InferencePoolsSkeleton holds the page while its Workspace resolves. */
export function InferencePoolsSkeleton() {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <PoolsSkeleton canCreate scope={{ basePath: "", workspaceId: "" }} />
    </div>
  )
}

function PoolsSkeleton({
  canCreate,
  scope,
}: {
  canCreate: boolean
  scope: InferencePoolActionScope
}) {
  return (
    <>
      <PageHeader
        action={
          canCreate ? (
            <Button disabled>
              <Plus />
              New pool
            </Button>
          ) : undefined
        }
      />
      <InferencePoolTable canCreate={canCreate} scope={scope} />
    </>
  )
}

async function Pools({
  capabilities,
  pageToken,
  scope,
}: {
  capabilities: ResourceCapabilities
  pageToken?: string
  scope: InferencePoolActionScope
}) {
  const [pools, providers] = await Promise.all([
    listInferencePoolsPageCachedQuery({ limit: 50, page_token: pageToken }, scope.workspaceId),
    listInferenceProvidersCachedQuery(scope.workspaceId),
  ])
  if (pools.error) {
    return (
      <>
        <PageHeader />
        <RequestError title="Could not load inference pools" error={pools.error} />
      </>
    )
  }
  if (providers.error) {
    return (
      <>
        <PageHeader />
        <RequestError title="Could not load model providers" error={providers.error} />
      </>
    )
  }
  return (
    <>
      <PageHeader
        action={
          capabilities.create ? (
            <NewInferencePoolButton providers={providers.providers} scope={scope} />
          ) : undefined
        }
      />
      <InferencePoolTable
        canCreate={capabilities.create}
        page={{ ...pools, providers: providers.providers }}
        scope={scope}
      />
    </>
  )
}

function PageHeader({ action }: { action?: ReactNode }) {
  return <AdministrationPageHeader actions={action} title="Pools" />
}
