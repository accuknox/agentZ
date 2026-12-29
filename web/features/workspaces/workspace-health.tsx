"use client"

import {
  experimental_streamedQuery as streamedQuery,
  queryOptions,
  useQuery,
} from "@tanstack/react-query"
import { ClusterLimits } from "@/components/cluster-limits"
import { CircleAlert } from "lucide-react"
import type { ReactNode } from "react"
import { FeaturesNotice, UnavailableFeatures } from "@/components/cluster-features"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { RelativeDateTime } from "@/components/ui/table"
import { gatewayAuthenticatedFetch, getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { watchWorkspaceHealth, type WatchWorkspaceHealthEvent } from "@/lib/gateway/client"
import { follow } from "@/lib/stream"

/** Null means the caller lost access, which ends the watch. */
type Health = WatchWorkspaceHealthEvent | null

async function* healthEvents(workspaceId: string, signal: AbortSignal): AsyncGenerator<Health> {
  const events = follow<Health>(signal, async (connection) => {
    let denied = false
    const { stream } = await watchWorkspaceHealth({
      baseUrl: await getGatewayBaseURL(),
      headers: { "X-AgentZ-Workspace-ID": workspaceId },
      signal: connection,
      sseMaxRetryAttempts: 1,
      fetch: async (input, init) => {
        const response = await gatewayAuthenticatedFetch(input, init)
        denied = [401, 403, 404].includes(response.status)
        return response
      },
    })
    return (async function* () {
      yield* stream
      if (denied) yield null
    })()
  })
  for await (const event of events) {
    yield event
    if (event === null) return
  }
}

/** Every view of a workspace in a tab shares one stream. */
export function useWorkspaceHealth(workspaceId: string) {
  const { data } = useQuery(
    queryOptions({
      queryKey: ["watchWorkspaceHealth", workspaceId] as const,
      queryFn: streamedQuery<Health, Health>({
        initialValue: null,
        reducer: (_, event) => event,
        refetchMode: "append",
        streamFn: ({ signal }) => healthEvents(workspaceId, signal),
      }),
      refetchOnMount: "always",
      refetchOnReconnect: "always",
      refetchOnWindowFocus: false,
      staleTime: Infinity,
    })
  )
  return data ?? undefined
}

const noFeatures: WatchWorkspaceHealthEvent["unavailable_features"] = []

/** Lets every action in the workspace know what its cluster cannot serve. */
export function WorkspaceFeatures({
  children,
  workspaceId,
}: {
  children: ReactNode
  workspaceId: string
}) {
  const health = useWorkspaceHealth(workspaceId)
  return (
    <UnavailableFeatures value={health?.unavailable_features ?? noFeatures}>
      {children}
    </UnavailableFeatures>
  )
}

export function WorkspaceHealthBanner({ workspaceId }: { workspaceId: string }) {
  const health = useWorkspaceHealth(workspaceId)
  return health ? <HealthNotice health={health} /> : null
}

export function WorkspaceLimits({ workspaceId }: { workspaceId: string }) {
  const health = useWorkspaceHealth(workspaceId)
  return health ? <LimitsNotice health={health} /> : null
}

/** Explains an unusable cluster, or else the features its version cannot serve. */
export function HealthNotice({ health }: { health: WatchWorkspaceHealthEvent }) {
  const { availability, confirmed_at, placement, unavailable_features } = health
  if (availability.state === "unavailable") {
    return (
      <div className="px-4 pt-4 md:px-6">
        <Alert variant="warning">
          <CircleAlert aria-hidden="true" />
          <AlertTitle>{placement} is unavailable</AlertTitle>
          <AlertDescription>
            <p>
              {availability.message}
              {availability.code === "offline" ? " Work already running there can continue." : null}
            </p>
            {confirmed_at ? (
              <p>
                Last confirmed <RelativeDateTime value={confirmed_at} />
              </p>
            ) : null}
          </AlertDescription>
        </Alert>
      </div>
    )
  }
  return <FeaturesNotice features={unavailable_features} placement={placement} />
}

export function LimitsNotice({ health }: { health: WatchWorkspaceHealthEvent }) {
  const { availability, capacity_confirmed_at, exhausted, placement } = health
  if (availability.code === "removed") return null
  return (
    <ClusterLimits title={`${placement} has reached a limit`} exhausted={exhausted}>
      {capacity_confirmed_at ? (
        <p>
          Last confirmed <RelativeDateTime value={capacity_confirmed_at} />
        </p>
      ) : null}
    </ClusterLimits>
  )
}
