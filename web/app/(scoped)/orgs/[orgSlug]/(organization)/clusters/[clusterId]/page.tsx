import { Suspense } from "react"
import type { Metadata } from "next"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
  AdministrationState,
} from "@/components/administration"
import { RequestError } from "@/components/request-error"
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
      <Suspense fallback={<AdministrationPageHeaderSkeleton breadcrumb meta />}>
        <ClusterSetup {...props} />
      </Suspense>
    </div>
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
