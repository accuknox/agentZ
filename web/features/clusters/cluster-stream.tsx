"use client"

import { useEffect, useState } from "react"
import { AdministrationState } from "@/components/administration"
import { gatewayAuthenticatedFetch, getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { watchClusters, type Cluster } from "@/lib/gateway/client"
import { follow } from "@/lib/stream"
import { ClusterTable } from "./cluster-table"

export function useClusters(organizationId: string, initial: Cluster[], clusterId?: string) {
  const [rows, setRows] = useState<Cluster[]>()
  const [reconnecting, setReconnecting] = useState(false)
  const [forbidden, setForbidden] = useState(false)

  useEffect(() => {
    const controller = new AbortController()
    async function watch() {
      const events = follow(
        controller.signal,
        async (signal) => {
          const { stream } = await watchClusters({
            baseUrl: await getGatewayBaseURL(signal),
            query: { cluster_id: clusterId },
            signal,
            sseMaxRetryAttempts: 1,
            fetch: async (input, init) => {
              const response = await gatewayAuthenticatedFetch(input, init, organizationId)
              if (!signal.aborted && [401, 403, 404].includes(response.status)) {
                if (response.status === 404) setRows([])
                else setForbidden(true)
                controller.abort()
              }
              return response
            },
          })
          return stream
        },
        setReconnecting
      )
      for await (const { clusters, snapshot } of events) {
        if (controller.signal.aborted) return
        if (snapshot) {
          setRows(clusters)
          continue
        }
        const changes = new Map(clusters.map((row) => [row.id, row]))
        setRows((previous) => previous?.map((row) => changes.get(row.id) ?? row))
      }
    }
    void watch()
    return () => controller.abort()
  }, [clusterId, organizationId])

  return {
    clusters: rows ?? initial,
    forbidden,
    notice: reconnecting ? (
      <span role="status" className="px-4 text-sm text-muted-foreground md:px-6">
        Reconnecting...
      </span>
    ) : null,
  }
}

export function LiveClusterTable({
  organizationId,
  orgSlug,
  canRegister,
  initial,
}: {
  organizationId: string
  orgSlug: string
  canRegister: boolean
  initial: Cluster[]
}) {
  const { clusters, forbidden, notice } = useClusters(organizationId, initial)
  if (forbidden) return <AdministrationState kind="forbidden" />
  return (
    <>
      {notice}
      <ClusterTable page={{ canRegister, clusters, orgSlug }} />
    </>
  )
}
