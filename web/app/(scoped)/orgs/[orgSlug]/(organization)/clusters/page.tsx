import { Suspense } from "react"
import Link from "next/link"
import { Plus } from "lucide-react"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { RequestError } from "@/components/request-error"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { canRegisterCluster, listClusters } from "@/data/clusters"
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
          <Suspense fallback={<Skeleton className="h-8 w-34" />}>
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

async function RegisterAction({ params }: Props) {
  const { orgSlug } = await params
  const canRegister = await canRegisterCluster(orgSlug)
  if (canRegister === undefined) return null
  if (!canRegister) {
    const page = await listClusters(orgSlug)
    return page?.clusters?.length ? (
      <span className="text-sm text-muted-foreground">Registration is off</span>
    ) : null
  }
  return (
    <Button asChild>
      <Link href={`/orgs/${orgSlug}/clusters/new`}>
        <Plus data-icon="inline-start" />
        Register cluster
      </Link>
    </Button>
  )
}

async function Clusters({ params }: Props) {
  const { orgSlug } = await params
  const [page, canRegister] = await Promise.all([
    listClusters(orgSlug),
    canRegisterCluster(orgSlug),
  ])
  if (!page) return <AdministrationState kind="forbidden" />
  if (page.error) return <RequestError title="Could not load clusters" error={page.error} />
  return (
    <>
      <RememberRoute />
      <LiveClusterTable
        key={page.organizationId}
        organizationId={page.organizationId}
        orgSlug={orgSlug}
        canRegister={canRegister === true}
        initial={page.clusters}
      />
    </>
  )
}
