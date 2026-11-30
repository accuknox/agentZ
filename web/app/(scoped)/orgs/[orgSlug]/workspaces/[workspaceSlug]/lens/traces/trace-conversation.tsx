"use client"

import { useState } from "react"
import { infiniteQueryOptions, useInfiniteQuery } from "@tanstack/react-query"
import { ArrowUpRight, Bot, MessageSquare, Wrench, CircleAlert } from "lucide-react"
import { AgentIcon } from "@/components/agent-readiness"
import { Transcript } from "@/components/blocks/transcript/transcript"
import { getTraceRecordingAction } from "@/data/lens.actions"
import type { TraceListItem } from "@/data/types"
import type { AppSpan, Span } from "@/lib/gateway/client"
import { dayjs, formatDurationMs } from "@/lib/format"
import { Button } from "@/components/ui/button"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { TablePagination } from "@/components/table-pagination"
import {
  TraceInspectorDetail,
  TraceInspectorLayout,
  TraceInspectorRow,
  TraceInspectorSkeleton,
} from "@/components/trace-inspector"

export function TraceConversation({
  trace,
  workspaceId,
  onInspect,
}: {
  trace: TraceListItem
  workspaceId: string
  onInspect: (span: AppSpan | Span) => void
}) {
  const [pageIndex, setPageIndex] = useState(0)
  const [selectedKey, setSelectedKey] = useState<string>()
  const promptLabel = trace.subject.kind === "app" ? "Request" : "User"
  const recording = useInfiniteQuery(
    infiniteQueryOptions({
      queryKey: ["trace-recording", workspaceId, trace.subject, trace.traceId],
      initialPageParam: "",
      queryFn: async ({ pageParam }) => {
        const result = await getTraceRecordingAction(
          trace.subject,
          trace.traceId,
          workspaceId,
          pageParam || undefined
        )
        if (result.error) throw new Error(result.error.message)
        return result.data
      },
      getNextPageParam: (page) => page.nextPageToken || undefined,
      staleTime: 30_000,
      refetchOnWindowFocus: false,
      retry: false,
    })
  )
  const pages = recording.data?.pages ?? []
  const steps = pages.flatMap((page) => page.steps)
  const pageKeys = new Set(pages[pageIndex]?.steps.map((step) => step.key))
  const items = steps.map((step) => {
    let label = "Assistant"
    if (step.kind === "prompt") label = promptLabel
    if (step.kind === "tool") label = step.span.tool_name || step.span.name
    const durationMs = step.kind === "prompt" ? null : step.span.duration_ms
    const tokens =
      step.kind === "response" &&
      step.span.input_tokens !== null &&
      step.span.output_tokens !== null
        ? step.span.input_tokens + step.span.output_tokens
        : undefined
    const offsetMs = Math.max(
      dayjs(step.span.start_time).valueOf() - dayjs(trace.startedAt).valueOf(),
      0
    )
    return {
      step,
      label,
      tokens,
      duration: durationMs === null ? undefined : formatDurationMs(durationMs),
      durationPercent:
        trace.durationMs !== null && trace.durationMs > 0 && durationMs !== null
          ? Math.min((durationMs / trace.durationMs) * 100, 100)
          : 0,
      offsetPercent:
        trace.durationMs !== null && trace.durationMs > 0
          ? Math.min((offsetMs / trace.durationMs) * 100, 100)
          : 0,
    }
  })
  const navigation = items.filter((item) => pageKeys.has(item.step.key))
  const selected = navigation.find((item) => item.step.key === selectedKey) ?? navigation[0]
  const byKey = new Map(items.map((item) => [item.step.key, item]))

  if (recording.isPending) return <TraceInspectorSkeleton />

  return (
    <TraceInspectorLayout
      title="Conversation"
      pagination={
        <TablePagination
          canGoPrevious={pageIndex > 0}
          canGoNext={pageIndex < pages.length - 1 || recording.hasNextPage}
          pending={recording.isFetchingNextPage}
          goPrevious={() => {
            setPageIndex(pageIndex - 1)
            setSelectedKey(undefined)
          }}
          goNext={async () => {
            if (pageIndex === pages.length - 1) {
              const result = await recording.fetchNextPage()
              if (result.isError) return
            }
            setPageIndex(pageIndex + 1)
            setSelectedKey(undefined)
          }}
        />
      }
      navigation={
        navigation.length ? (
          navigation.map((item) => (
            <TraceInspectorRow
              key={item.step.key}
              label={item.label}
              icon={
                item.step.kind === "prompt" ? (
                  <MessageSquare />
                ) : item.step.kind === "tool" ? (
                  <Wrench />
                ) : trace.subject.kind === "agent" ? (
                  <AgentIcon name={trace.subject.name} workspaceId={workspaceId} />
                ) : (
                  <Bot />
                )
              }
              selected={selected?.step.key === item.step.key}
              onClick={() => setSelectedKey(item.step.key)}
              depth={0}
              duration={item.duration}
              tokens={item.tokens}
              id={item.step.span.span_id}
              hasError={item.step.kind !== "prompt" && item.step.span.status_code === "ERROR"}
              timelineClass={item.step.kind === "tool" ? "bg-chart-4" : "bg-chart-1"}
              durationPercent={item.durationPercent}
              offsetPercent={item.offsetPercent}
            />
          ))
        ) : (
          <p className="px-4 py-10 text-sm text-muted-foreground lg:px-5">No messages</p>
        )
      }
    >
      <TraceInspectorDetail
        title="Conversation"
        started={trace.startedDate}
        duration={trace.duration}
        tokens={trace.totalTokens ?? undefined}
      >
        {recording.error ? (
          <Alert variant="destructive">
            <CircleAlert aria-hidden="true" />
            <AlertDescription>
              {recording.error.message}
              <Button variant="link" size="sm" onClick={() => recording.refetch()}>
                Retry
              </Button>
            </AlertDescription>
          </Alert>
        ) : null}
        <div className="mx-auto w-full max-w-3xl min-w-0">
          {items.length ? (
            <Transcript
              rows={steps.flatMap((step) => step.rows)}
              scope={`trace:${trace.traceId}`}
              selected={selected?.step.key}
              actions={(row) => {
                const item = byKey.get(row.key)
                if (!item) return null
                const { span } = item.step
                return (
                  <>
                    {item.step.kind === "response" ? (
                      <span className="flex items-center gap-2 px-1 text-xs text-muted-foreground">
                        {span.model ? <span>{span.model}</span> : null}
                        {item.duration ? <span>{item.duration}</span> : null}
                        {item.tokens !== undefined ? (
                          <span>{item.tokens.toLocaleString()} tokens</span>
                        ) : null}
                      </span>
                    ) : null}
                    <Button
                      variant="ghost"
                      size="icon-xs"
                      className="text-muted-foreground"
                      aria-label={`View ${item.label.toLowerCase()} span`}
                      title="View span"
                      onClick={() => onInspect(span)}
                    >
                      <ArrowUpRight />
                    </Button>
                  </>
                )
              }}
            />
          ) : recording.error ? null : (
            <p className="text-sm text-muted-foreground">
              No conversation content was captured. Details are available in Spans.
            </p>
          )}
        </div>
      </TraceInspectorDetail>
    </TraceInspectorLayout>
  )
}
