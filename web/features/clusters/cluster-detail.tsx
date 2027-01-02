"use client"

import { useEffect } from "react"
import type { Route } from "next"
import { useRouter } from "next/navigation"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import type { Cluster } from "@/lib/gateway/client"
import { useClusters } from "./cluster-stream"
import { ClusterIdentifier } from "./cluster-identifier"
import { clusterStatus, Status } from "@/components/status"
import { ClusterCapacity } from "./cluster-capacity"
import { ClusterConnection } from "./cluster-connection"
import { ClusterEncryptionKey } from "./cluster-encryption-key"
import { ClusterEnrollment } from "./cluster-enrollment"
import { ClusterJourney } from "./cluster-journey"
import { ClusterRemoval } from "./cluster-removal"
import { ClusterSettings } from "./cluster-settings"
import { RelativeDateTime } from "@/components/ui/table"

export function ClusterDetail({
  organizationId,
  orgSlug,
  initial,
  canRegister,
  addresses,
}: {
  organizationId: string
  orgSlug: string
  initial: Cluster
  canRegister: boolean
  addresses: string[]
}) {
  const {
    clusters: [cluster],
    notice,
    forbidden,
  } = useClusters(organizationId, [initial], initial.id)
  const router = useRouter()
  const clustersPage = `/orgs/${orgSlug}/clusters` as Route
  const deleted = !forbidden && !cluster
  useEffect(() => {
    if (deleted) router.replace(clustersPage)
  }, [clustersPage, deleted, router])
  if (forbidden) return <AdministrationState kind="forbidden" />
  if (!cluster) return null
  const { connection, dependencies, removal } = cluster
  // An abandoned cluster is gone for good, so its last report is only history.
  const abandoned = removal?.state === "abandoned"

  return (
    <>
      {notice}
      <AdministrationPageHeader
        actions={
          !removal ? (
            <ClusterSettings cluster={cluster} orgSlug={orgSlug} canRegister={canRegister} />
          ) : undefined
        }
        meta={
          <>
            <Status {...clusterStatus(cluster)} />
            {connection.worker_version ? (
              <span className="text-muted-foreground">Worker {connection.worker_version}</span>
            ) : null}
            {connection.last_contact_at ? (
              <span className="text-muted-foreground">
                Last contact <RelativeDateTime value={connection.last_contact_at} />
              </span>
            ) : null}
            {dependencies && cluster.joined && !removal ? (
              <span className="text-muted-foreground">
                {dependencies.workspaces}{" "}
                {dependencies.workspaces === 1 ? "workspace" : "workspaces"}
              </span>
            ) : null}
            {removal ? (
              <span className="flex min-w-0 items-center gap-1 text-muted-foreground">
                Installation ID <ClusterIdentifier value={cluster.id} label="installation ID" />
              </span>
            ) : null}
          </>
        }
        parents={[{ href: clustersPage, label: "Clusters" }]}
        title={cluster.name}
      />
      <div className="min-w-0">
        {removal ? <ClusterRemoval cluster={cluster} orgSlug={orgSlug} /> : null}
        <ClusterJourney
          addresses={addresses}
          cluster={cluster}
          orgSlug={orgSlug}
          canRegister={canRegister}
        >
          {!abandoned ? (
            <ClusterEnrollment canRegister={canRegister} cluster={cluster} orgSlug={orgSlug} />
          ) : null}
          {cluster.joined && !abandoned ? <ClusterConnection cluster={cluster} /> : null}
          {cluster.joined && !removal ? (
            <ClusterEncryptionKey cluster={cluster} orgSlug={orgSlug} />
          ) : null}
          {cluster.joined && !abandoned && (cluster.capacity || !removal) ? (
            <ClusterCapacity
              capacity={cluster.capacity}
              connected={connection.state === "connected"}
            />
          ) : null}
        </ClusterJourney>
      </div>
    </>
  )
}
