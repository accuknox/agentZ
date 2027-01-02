import { Suspense } from "react"
import type { Metadata } from "next"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
  AdministrationState,
} from "@/components/administration"
import { Skeleton } from "@/components/ui/skeleton"
import { RequestError } from "@/components/request-error"
import { ClusterCapacitySkeleton } from "@/features/clusters/cluster-capacity"
import { ClusterDetail } from "@/features/clusters/cluster-detail"
import { canRegisterCluster, getCluster, getClusterAddresses } from "@/data/clusters"
import { missingRoute, RememberRoute } from "@/data/route-memory"
type Props = PageProps<"/orgs/[orgSlug]/clusters/[clusterId]">

export async function generateMetadata({ params }: Props): Promise<Metadata> {
  const { orgSlug, clusterId } = await params
  const result = await getCluster(orgSlug, clusterId)
  return { title: result?.cluster?.name ?? "Cluster" }
}

export default function ClusterPage(props: Props) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <Suspense fallback={<ClusterDetailSkeleton />}>
        <ClusterSetup {...props} />
      </Suspense>
    </div>
  )
}

function ClusterDetailSkeleton() {
  return (
    <>
      <AdministrationPageHeaderSkeleton
        breadcrumb
        meta={["w-16", "w-18", "w-32", "w-20"].map((width) => (
          <Skeleton key={width} className={`my-0.5 h-3 ${width}`} />
        ))}
        actions={<Skeleton className="h-8 w-23" />}
      />
      <div role="status" aria-label="Loading cluster">
        <div className="grid grid-cols-3 gap-2 border-t px-4 py-4 md:px-6">
          {["Connection", "Readiness", "Features"].map((label) => (
            <div key={label} className="min-w-0 space-y-1">
              <div className="flex h-5 items-center">
                <Skeleton className="h-3.5 w-20 max-w-full" />
              </div>
              <div className="flex min-h-5 flex-wrap items-center gap-x-2 gap-y-1">
                <Skeleton className="my-0.5 h-3 w-16 max-w-full" />
                {label === "Readiness" && <Skeleton className="my-0.5 h-3 w-20 max-w-full" />}
              </div>
            </div>
          ))}
        </div>
        <div className="flex flex-wrap items-center justify-between gap-3 border-t px-4 py-4 md:px-6">
          <div className="min-w-0 space-y-1">
            <div className="flex h-5 items-center">
              <Skeleton className="h-4 w-32" />
            </div>
            <div className="flex flex-wrap items-center gap-x-3">
              <Skeleton className="my-1.5 h-3 w-72 max-w-full" />
              <Skeleton className="my-1 h-3 w-56 max-w-full" />
            </div>
          </div>
          <Skeleton className="h-8 w-28" />
        </div>
        <ClusterCapacitySkeleton />
      </div>
    </>
  )
}

async function ClusterSetup({ params }: Props) {
  const { orgSlug, clusterId } = await params
  const [result, canRegister, addresses] = await Promise.all([
    getCluster(orgSlug, clusterId),
    canRegisterCluster(orgSlug),
    getClusterAddresses(orgSlug),
  ])
  if (result === undefined) {
    return (
      <>
        <AdministrationPageHeader title="Cluster" />
        <AdministrationState kind="forbidden" />
      </>
    )
  }
  if (!result) return missingRoute()
  if (result.error) {
    return (
      <>
        <AdministrationPageHeader title="Cluster" />
        <RequestError title="Could not load this cluster" error={result.error} />
      </>
    )
  }
  return (
    <>
      <RememberRoute />
      <ClusterDetail
        key={clusterId}
        initial={result.cluster}
        organizationId={result.organizationId}
        orgSlug={orgSlug}
        canRegister={canRegister === true}
        addresses={addresses}
      />
    </>
  )
}
