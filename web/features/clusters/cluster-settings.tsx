"use client"

import { CalendarDays, Fingerprint, Plug, Settings2 } from "lucide-react"
import { ClusterIdentifier } from "./cluster-identifier"
import { Button } from "@/components/ui/button"
import { RelativeDateTime } from "@/components/ui/table"
import type { Cluster } from "@/lib/gateway/client"
import { ClusterPlacement } from "./cluster-placement"
import { ClusterRemoval } from "./cluster-removal"
import { DisconnectCluster } from "./cluster-enrollment"
import { ClusterSheet } from "./cluster-sheet"

export function ClusterSettings({
  cluster,
  orgSlug,
  canRegister,
}: {
  cluster: Cluster
  orgSlug: string
  canRegister: boolean
}) {
  return (
    <ClusterSheet
      title="Settings"
      description={cluster.name}
      trigger={
        <Button variant="outline">
          <Settings2 data-icon="inline-start" />
          Settings
        </Button>
      }
    >
      <dl className="space-y-4 px-4 py-5">
        <div>
          <dt className="flex items-center gap-2 font-medium">
            <Fingerprint aria-hidden className="size-4 text-primary" />
            Installation ID
          </dt>
          <dd>
            <ClusterIdentifier value={cluster.id} label="installation ID" />
          </dd>
        </div>
        <div>
          <dt className="flex items-center gap-2 font-medium">
            <CalendarDays aria-hidden className="size-4 text-muted-foreground" />
            Registered
          </dt>
          <dd>
            <RelativeDateTime value={cluster.created_at} />
          </dd>
        </div>
      </dl>
      <ClusterPlacement
        canRegister={canRegister}
        clusterId={cluster.id}
        enabled={cluster.placement_enabled}
        orgSlug={orgSlug}
      />
      {cluster.enrollment?.state === "active" ? (
        <section className="flex flex-wrap items-center justify-between gap-3 px-4 py-5">
          <h2 className="flex items-center gap-2 font-medium">
            <Plug aria-hidden className="size-4 text-muted-foreground" />
            Connection
          </h2>
          <DisconnectCluster cluster={cluster} orgSlug={orgSlug} />
        </section>
      ) : null}
      <ClusterRemoval cluster={cluster} orgSlug={orgSlug} />
    </ClusterSheet>
  )
}
