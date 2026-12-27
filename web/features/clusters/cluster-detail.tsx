"use client"

import type { Route } from "next"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import type { Cluster } from "@/lib/gateway/client"
import { useClusters } from "./cluster-stream"
import { ClusterIdentifier } from "./cluster-identifier"
import { clusterStatus, Status } from "@/components/status"
import { ClusterCapacity } from "@/features/clusters/cluster-capacity"
import { ClusterConnection } from "@/features/clusters/cluster-connection"
import { ClusterEncryptionKey } from "@/features/clusters/cluster-encryption-key"
import { ClusterEnrollment } from "@/features/clusters/cluster-enrollment"
import { ClusterJourney } from "@/features/clusters/cluster-journey"
import { ClusterRemoval } from "@/features/clusters/cluster-removal"
import { ClusterSettings } from "@/features/clusters/cluster-settings"
import { RelativeDateTime } from "@/components/ui/table"
import { isClusterRetired } from "@/lib/resource-target"

export function ClusterDetail({
  organizationId,
  orgSlug,
  initial,
  canRegister,
}: {
  organizationId: string
  orgSlug: string
  initial: Cluster
  canRegister: boolean
}) {
  const {
    clusters: [cluster],
    notice,
    forbidden,
  } = useClusters(organizationId, [initial], initial.id)
  if (forbidden || !cluster) return <AdministrationState kind="forbidden" />
  const { connection, dependencies, removal } = cluster
  const retired = isClusterRetired(cluster)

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
        parents={[{ href: `/orgs/${orgSlug}/clusters` as Route, label: "Clusters" }]}
        title={cluster.name}
      />
      <div className="min-w-0">
        {removal ? <ClusterRemoval cluster={cluster} orgSlug={orgSlug} /> : null}
        <ClusterJourney cluster={cluster} orgSlug={orgSlug} canRegister={canRegister}>
          {!retired ? (
            <ClusterEnrollment canRegister={canRegister} cluster={cluster} orgSlug={orgSlug} />
          ) : null}
          {cluster.joined && !retired ? <ClusterConnection cluster={cluster} /> : null}
          {cluster.joined && !removal ? (
            <ClusterEncryptionKey cluster={cluster} orgSlug={orgSlug} />
          ) : null}
          {cluster.joined && !retired && (cluster.capacity || !removal) ? (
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
