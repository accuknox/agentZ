import { Suspense } from "react"
import type { Route } from "next"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { Skeleton } from "@/components/ui/skeleton"
import { canRegisterCluster } from "@/data/clusters"
import { RememberRoute } from "@/data/route-memory"
import { ClusterJourney } from "@/features/clusters/cluster-journey"
import { ClusterForm } from "@/features/clusters/cluster-form"

export const metadata = { title: "Register cluster" }

type Props = PageProps<"/orgs/[orgSlug]/clusters/new">

export default function NewClusterPage(props: Props) {
  return (
    <div className="flex min-w-0 flex-col gap-6">
      <AdministrationPageHeader title="Register cluster" />
      <Suspense
        fallback={
          <div
            aria-label="Loading cluster form"
            className="flex max-w-2xl flex-col gap-6 px-4 pb-6 md:px-6"
            role="status"
          >
            <div className="flex flex-col gap-2">
              <div className="flex h-5 items-center">
                <Skeleton className="h-3.5 w-12" />
              </div>
              <Skeleton className="h-8 w-full" />
            </div>
            <div className="flex flex-wrap justify-end gap-2">
              <Skeleton className="h-8 w-16" />
              <Skeleton className="h-8 w-36" />
            </div>
          </div>
        }
      >
        <NewCluster {...props} />
      </Suspense>
    </div>
  )
}

async function NewCluster({ params }: Props) {
  const { orgSlug } = await params
  const canRegister = await canRegisterCluster(orgSlug)
  if (canRegister === undefined) return <AdministrationState kind="forbidden" />
  if (!canRegister) {
    return (
      <AdministrationState
        kind="empty"
        title="Cluster registration is turned off"
        description="Existing clusters remain accessible."
      />
    )
  }
  return (
    <>
      <RememberRoute />
      <ClusterJourney canRegister orgSlug={orgSlug} />
      <ClusterForm clustersHref={`/orgs/${orgSlug}/clusters` as Route} orgSlug={orgSlug} />
    </>
  )
}
