"use client"

import { useState, useSyncExternalStore } from "react"
import dynamic from "next/dynamic"
import { focusManager, partialMatchKey, queryOptions, useQuery } from "@tanstack/react-query"
import { Moon, RefreshCw } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { DashboardWidgetBodySkeleton } from "@/features/dashboards/dashboard-skeleton"
import { browserCall } from "@/lib/gateway/call"
import { getAgentCompute, type GetAgentComputeData } from "@/lib/gateway/client"
import { cn } from "@/lib/utils"

const Charts = dynamic(() => import("./compute-charts"), { ssr: false, loading: ChartSkeletons })
type Range = GetAgentComputeData["query"]["range"]
const ranges: Range[] = ["1h", "6h", "24h"]

export function AgentComputeView({
  workspaceId,
  agentName,
  createdAt,
}: {
  workspaceId: string
  agentName: string
  createdAt: string
}) {
  const [range, setRange] = useState<Range>("1h")
  const interval = range === "24h" ? 60_000 : 30_000
  const visible = useSyncExternalStore(
    focusManager.subscribe,
    () => focusManager.isFocused(),
    () => false
  )
  const agentKey = ["agent-compute", workspaceId, agentName, createdAt] as const
  const { data, isError, isFetching, isPlaceholderData, refetch } = useQuery(
    queryOptions({
      queryKey: [...agentKey, range] as const,
      subscribed: visible,
      queryFn: async ({ client, signal, queryKey: [, workspaceId, agentName] }) => {
        const { data, error, response } = await getAgentCompute({
          ...browserCall(workspaceId, signal),
          path: { agentName },
          query: { range },
        })
        if (!error) return data
        if (
          response?.status === 401 ||
          response?.status === 403 ||
          response?.status === 404 ||
          error.code === "forbidden"
        ) {
          client.setQueriesData({ queryKey: agentKey }, null)
          return null
        }
        throw error
      },
      placeholderData: (previous, query) =>
        query && partialMatchKey(query.queryKey, agentKey) ? previous : undefined,
      retry: false,
      staleTime: (query) => (query.state.data === null ? 0 : interval),
      refetchInterval: (query) => (query.state.data === null ? false : interval),
    })
  )

  const sleeping = data?.status === "SLEEPING"
  return (
    <div className="@container space-y-4 px-4 pb-6 md:px-6">
      <div className="flex items-center justify-between gap-2">
        <h2 className="flex items-center gap-2 text-base leading-4 font-semibold tracking-tight">
          <span className={cn(sleeping && "@max-md:sr-only")}>Resource usage</span>
          {sleeping && (
            <span className="inline-flex items-center gap-1 text-sm @md:text-xs @md:font-normal @md:tracking-normal @md:text-muted-foreground">
              <Moon className="size-3.5" />
              Sleeping
            </span>
          )}
        </h2>
        <div className="flex items-center gap-2">
          <div
            role="group"
            aria-label="Time range"
            className="inline-flex rounded-lg bg-muted p-0.5"
          >
            {ranges.map((option) => (
              <button
                key={option}
                type="button"
                aria-pressed={option === range}
                aria-label={`Last ${option}`}
                onClick={() => setRange(option)}
                className="h-7 min-w-11 rounded-md px-2 text-xs font-medium text-muted-foreground tabular-nums hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring aria-pressed:bg-background aria-pressed:text-foreground aria-pressed:shadow-sm"
              >
                {option}
              </button>
            ))}
          </div>
          <Button
            size="icon"
            variant="outline"
            aria-label="Refresh compute metrics"
            disabled={isFetching}
            onClick={() => void refetch()}
          >
            <RefreshCw className={cn("size-3.5", isFetching && "motion-safe:animate-spin")} />
          </Button>
        </div>
      </div>
      {(isError || data === null) && (
        <div
          role="alert"
          className="flex items-center justify-between gap-3 rounded-xl border p-4 text-sm"
        >
          {data === null
            ? "You no longer have access to compute metrics."
            : data
              ? "Could not refresh metrics. Showing the last readings."
              : "Could not load compute metrics."}
          <Button size="sm" variant="outline" onClick={() => void refetch()} disabled={isFetching}>
            Retry
          </Button>
        </div>
      )}
      <div
        aria-busy={isFetching}
        inert={isPlaceholderData}
        className="grid gap-4 transition-opacity inert:opacity-60 @3xl:grid-cols-2"
      >
        {data ? (
          <Charts points={data.points} />
        ) : (
          data === undefined && !isError && <ChartSkeletons />
        )}
      </div>
    </div>
  )
}

export function ComputeSkeleton() {
  return (
    <div className="@container space-y-4 px-4 pb-6 md:px-6">
      <div className="flex items-center justify-between gap-2">
        <Skeleton className="h-5 w-28" />
        <Skeleton className="h-8 w-44 shrink-0" />
      </div>
      <div className="grid gap-4 @3xl:grid-cols-2">
        <ChartSkeletons />
      </div>
    </div>
  )
}

function ChartSkeletons() {
  return (
    <>
      {Array.from({ length: 4 }, (_, index) => (
        <section
          key={index}
          aria-label="Loading compute metrics"
          className="flex h-72 min-w-0 flex-col gap-3 rounded-xl border bg-card p-4 shadow-xs"
        >
          <Skeleton className="h-5 w-24" />
          <Skeleton className="h-7 w-32" />
          <div className="min-h-0 flex-1">
            <DashboardWidgetBodySkeleton />
          </div>
        </section>
      ))}
    </>
  )
}
