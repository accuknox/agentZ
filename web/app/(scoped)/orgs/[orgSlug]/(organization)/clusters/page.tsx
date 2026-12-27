import { cache, Suspense } from "react"
import type { Route } from "next"
import Link from "next/link"
import { Plus } from "lucide-react"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { RequestError } from "@/components/request-error"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { listClusters } from "@/data/clusters"
import { RememberRoute } from "@/data/route-memory"
import { LiveClusterTable } from "@/features/clusters/cluster-stream"
import { ClusterTable } from "@/features/clusters/cluster-table"

export const metadata = { title: "Clusters" }

type Props = PageProps<"/orgs/[orgSlug]/clusters">

export default function ClustersPage(props: Props) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader
        title="Clusters"
        actions={
          <Suspense fallback={<Skeleton className="h-8 w-36" />}>
            <RegisterAction {...props} />
          </Suspense>
        }
      />
      <Suspense fallback={<ClusterTable />}>
        <Clusters {...props} />
      </Suspense>
    </div>
  )
}

const loadPage = cache(listClusters)

async function RegisterAction({ params }: Props) {
  const { orgSlug } = await params
  const page = await loadPage(orgSlug)
  if (!page || page.error) return null
  if (!page.canRegister) {
    return page.clusters.length ? (
      <span className="text-sm text-muted-foreground">Registration is off</span>
    ) : null
  }
  return (
    <Button asChild>
      <Link href={`/orgs/${orgSlug}/clusters/new` as Route}>
        <Plus data-icon="inline-start" />
        Register cluster
      </Link>
    </Button>
  )
}

async function Clusters({ params }: Props) {
  const { orgSlug } = await params
  const page = await loadPage(orgSlug)
  if (!page) return <AdministrationState kind="forbidden" />
  if (page.error) return <RequestError title="Could not load clusters" error={page.error} />
  return (
    <>
      <RememberRoute />
      <LiveClusterTable
        key={page.organizationId}
        organizationId={page.organizationId}
        orgSlug={orgSlug}
        canRegister={page.canRegister}
        initial={page.clusters}
      />
    </>
  )
}
