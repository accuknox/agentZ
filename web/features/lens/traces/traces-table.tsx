"use client"

import * as React from "react"
import dynamic from "next/dynamic"
import { useSearchParams } from "next/navigation"
import {
  Brain,
  CircleAlert,
  HardDrive,
  Network,
  Route,
  Server,
  Wrench,
  Cpu,
  MessageSquare,
} from "lucide-react"
import { keepPreviousData, queryOptions, skipToken, useQuery } from "@tanstack/react-query"
import {
  listTelemetryEvents,
  listTraceSpans,
  readSpanDetail,
  type SpanRef,
} from "@/features/lens/queries"
import { browserCall, unwrap } from "@/lib/gateway/call"
import type {
  AppSpan,
  Span,
  Error,
  ProcessObservabilityEvent,
  FileObservabilityEvent,
  NetworkObservabilityEvent,
} from "@/lib/gateway/client"
import type {
  SpanPage,
  TracePage,
  RuntimeTelemetryPage,
  RuntimeTelemetryTab,
  SpanDetailData,
  SpanListItem,
  TraceListItem,
  TraceSubject,
} from "@/data/types"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { AdminDataGrid } from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import { RequestError } from "@/components/request-error"
import { TablePagination, TokenTablePagination } from "@/components/table-pagination"
import { Sheet } from "@/components/ui/sheet"
import {
  TraceInspectorSheet,
  TraceInspectorSkeleton,
  TraceContentSkeleton,
  TraceInspectorLayout,
  TraceInspectorRow,
  TraceInspectorDetail,
  TraceTokenMeter,
  TraceContentPanel,
} from "@/components/trace-inspector"
import {
  TelemetryTable,
  ActionBadge,
  TruncateCell,
  type TelemetryTableColumn,
} from "@/features/lens/runtime-telemetry/telemetry-table"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { formatRecentTimestamp } from "@/lib/format"
import type { LensDateRange } from "@/features/lens/search-params"
import { ActivityGapNotice, ContentGapNotice } from "@/features/lens/content-gap"
import { useWorkspaceHealth } from "@/features/workspaces/workspace-health"
import { traceLayout, useTraceTable } from "./traces-grid"

const TraceConversation = dynamic(
  () => import("./trace-conversation").then((module) => module.TraceConversation),
  { loading: () => <TraceInspectorSkeleton conversation /> }
)

const lensStaleTime = 30_000
const offlineEmpty = "This cluster is offline. Recent activity may not be synced yet."

function spanDetailOptions(workspaceId: string, ref: SpanRef | undefined) {
  return queryOptions({
    queryKey: ["lens", "span", workspaceId, ref],
    queryFn: ref
      ? ({ signal }) => unwrap(readSpanDetail(ref, browserCall(workspaceId, signal)))
      : skipToken,
    // A gap can close at any time, so content is asked for again once revisited.
    staleTime: ({ state }) => (state.data?.gap ? 0 : lensStaleTime),
  })
}

function spanRef(span: SpanListItem): SpanRef {
  return { subject: span.subject, traceID: span.traceId, spanID: span.spanId, operationID: span.id }
}

/** usePageCursor remembers the tokens behind the current page of a token-paged list. */
function usePageCursor() {
  const [pages, setPages] = React.useState<(string | undefined)[]>([undefined])
  return {
    token: pages.at(-1),
    canGoPrevious: pages.length > 1,
    next: (token: string) => setPages((current) => [...current, token]),
    previous: () => setPages((current) => (current.length > 1 ? current.slice(0, -1) : current)),
    reset: () => setPages([undefined]),
  }
}

export function TracesTable({
  subject,
  data,
  error,
  range,
  workspaceId,
}: {
  subject: TraceSubject
  data?: TracePage
  error?: Error
  range: Pick<LensDateRange, "from" | "to">
  workspaceId: string
}) {
  "use no memo"

  const copilotStudio =
    subject.kind === "external-agent" && subject.providerKind === "microsoft-copilot-studio"
  const searchParams = useSearchParams()
  const offline = useWorkspaceHealth(workspaceId)?.availability.code === "offline"
  const [selectedTrace, setSelectedTrace] = React.useState(() =>
    data?.traces.find((trace) => trace.traceId === searchParams.get("trace_id"))
  )
  const table = useTraceTable(copilotStudio, data?.traces ?? [])

  if (error) {
    return <RequestError title="Could not load traces" error={error} />
  }

  if (!data) {
    return <AdministrationState kind="empty" title="No traces found" />
  }

  return (
    <Sheet
      open={selectedTrace !== undefined}
      onOpenChange={(open) => !open && setSelectedTrace(undefined)}
    >
      <div className="flex flex-col">
        <AdminDataGrid
          ariaLabel="Traces"
          emptyState={
            <AdministrationState
              description={
                offline ? offlineEmpty : "Choose another session or widen the date range."
              }
              kind="empty"
              title="No traces found"
            />
          }
          layout={traceLayout}
          onRowActivate={setSelectedTrace}
          pagination={
            data.traces.length > 0 ? (
              <div className="flex h-12 w-full items-center gap-3 px-6">
                <span className="text-xs text-muted-foreground">{data.traces.length} rows</span>
                <TokenTablePagination
                  nextPageToken={data.nextPageToken}
                  // Tokens are bound to their range, but a default one moves with the clock.
                  pinned={{ from: range.from, to: range.to }}
                />
              </div>
            ) : null
          }
          rowAriaLabel={(trace) => `View trace ${trace.traceId}`}
          rows={data.traces}
          table={table}
        />
      </div>
      <TraceInspector
        key={JSON.stringify([workspaceId, selectedTrace?.subject, selectedTrace?.traceId])}
        workspaceId={workspaceId}
        trace={selectedTrace}
      />
    </Sheet>
  )
}

type TraceInspectorTab = "conversation" | "spans" | "telemetry"

function TraceInspector({ workspaceId, trace }: { workspaceId: string; trace?: TraceListItem }) {
  const [tab, setTab] = React.useState<TraceInspectorTab>("spans")
  const [telemetryTab, setTelemetryTab] = React.useState<RuntimeTelemetryTab>("process")
  const [inspected, setInspected] = React.useState<SpanRef>()
  const spanCursor = usePageCursor()
  const telemetryCursor = usePageCursor()
  const searchParams = useSearchParams()
  const focusedSpanID = searchParams.get("span_id")
  const operationID = Number(searchParams.get("operation_id"))
  const linked =
    trace &&
    trace.traceId === searchParams.get("trace_id") &&
    focusedSpanID &&
    Number.isSafeInteger(operationID) &&
    operationID >= 1
      ? { subject: trace.subject, traceID: trace.traceId, spanID: focusedSpanID, operationID }
      : undefined
  const focused = useQuery(spanDetailOptions(workspaceId, inspected ?? linked))

  const spans = useQuery(
    queryOptions({
      queryKey: ["lens", "spans", workspaceId, trace?.subject, trace?.traceId, spanCursor.token],
      queryFn: trace
        ? ({ signal }) =>
            unwrap(
              listTraceSpans(
                trace.subject,
                trace.traceId,
                spanCursor.token,
                browserCall(workspaceId, signal)
              )
            )
        : skipToken,
      placeholderData: keepPreviousData,
      staleTime: lensStaleTime,
    })
  )

  const agentName = trace?.subject.kind === "agent" ? trace.subject.name : undefined
  const telemetry = useQuery(
    queryOptions({
      queryKey: [
        "lens",
        "telemetry",
        workspaceId,
        agentName,
        trace?.startedAt,
        trace?.endedAt,
        telemetryTab,
        telemetryCursor.token,
      ],
      queryFn:
        tab === "telemetry" && trace && agentName !== undefined
          ? ({ signal }) =>
              unwrap(
                listTelemetryEvents(
                  telemetryTab,
                  {
                    agentName,
                    from: trace.startedAt,
                    to: trace.endedAt,
                    pageToken: telemetryCursor.token,
                  },
                  browserCall(workspaceId, signal)
                )
              )
          : skipToken,
      placeholderData: keepPreviousData,
      staleTime: lensStaleTime,
    })
  )

  function inspect(span: AppSpan | Span) {
    if (!trace) return
    setInspected({
      subject: trace.subject,
      traceID: span.trace_id,
      spanID: span.span_id,
      operationID: span.id,
    })
    setTab("spans")
  }

  return (
    <Tabs
      value={tab}
      onValueChange={(value) => {
        if (value === "conversation" || value === "spans" || value === "telemetry") setTab(value)
      }}
    >
      <TraceInspectorSheet
        title={
          <span className="font-mono">
            {trace?.traceId ? `Trace ID: ${trace.traceId}` : "Trace inspector"}
          </span>
        }
        tabs={
          <TabsList className="gap-2">
            {trace ? (
              <TabsTrigger value="conversation" className="gap-2">
                <MessageSquare /> Conversation
              </TabsTrigger>
            ) : null}
            <TabsTrigger value="spans" className="gap-2">
              <Route /> Spans
            </TabsTrigger>
            {agentName !== undefined ? (
              <TabsTrigger value="telemetry" className="gap-2">
                <Server /> Runtime Telemetry
              </TabsTrigger>
            ) : null}
          </TabsList>
        }
      >
        {focused.error ? (
          <Alert variant="destructive" className="px-6 py-4">
            <CircleAlert aria-hidden="true" />
            <AlertDescription>{focused.error.message}</AlertDescription>
          </Alert>
        ) : null}
        {trace ? (
          <TabsContent value="conversation" className="m-0 h-full min-h-0">
            <TraceConversation trace={trace} workspaceId={workspaceId} onInspect={inspect} />
          </TabsContent>
        ) : null}
        <TabsContent value="spans" className="m-0 h-full min-h-0">
          <SpansInspectorContent
            workspaceId={workspaceId}
            trace={trace}
            data={spans.data}
            error={spans.error ?? undefined}
            pending={spans.isFetching}
            canGoPrevious={spanCursor.canGoPrevious}
            onNextPage={() => spans.data && spanCursor.next(spans.data.nextPageToken)}
            onPreviousPage={spanCursor.previous}
            focusedDetail={focused.data}
          />
        </TabsContent>
        <TabsContent value="telemetry" className="m-0 h-full min-h-0">
          <RuntimeTelemetryContent
            telemetryTab={telemetryTab}
            telemetryPage={telemetry.data?.tab === telemetryTab ? telemetry.data : undefined}
            error={telemetry.error ?? undefined}
            pagePending={telemetry.isFetching}
            onTabChange={(next) => {
              setTelemetryTab(next)
              telemetryCursor.reset()
            }}
            canGoPrevious={telemetryCursor.canGoPrevious}
            onNextPage={() => telemetry.data && telemetryCursor.next(telemetry.data.nextPageToken)}
            onPreviousPage={telemetryCursor.previous}
          />
        </TabsContent>
      </TraceInspectorSheet>
    </Tabs>
  )
}

function SpansInspectorContent({
  workspaceId,
  trace,
  data,
  error,
  pending,
  canGoPrevious,
  onNextPage,
  onPreviousPage,
  focusedDetail,
}: {
  workspaceId: string
  trace?: TraceListItem
  data?: SpanPage
  error?: { message: string }
  pending: boolean
  canGoPrevious: boolean
  onNextPage: () => void
  onPreviousPage: () => void
  focusedDetail?: SpanDetailData
}) {
  const [selectedOperationID, setSelectedOperationID] = React.useState<number>()
  const selectedID = selectedOperationID ?? focusedDetail?.span.id
  let selectedSpan = data?.spans.find((span) => span.id === selectedID)
  if (!selectedSpan && focusedDetail?.span.id === selectedID) selectedSpan = focusedDetail?.span
  selectedSpan ??= data?.spans[0]
  const detailQuery = useQuery(
    spanDetailOptions(workspaceId, selectedSpan && spanRef(selectedSpan))
  )

  if (pending && !data) {
    return <TraceInspectorSkeleton />
  }

  if (error) {
    return (
      <Alert className="px-6" variant="destructive">
        <CircleAlert aria-hidden="true" />
        <AlertDescription>{error.message}</AlertDescription>
      </Alert>
    )
  }

  if (!data) {
    return null
  }
  const offPageSpan = focusedDetail?.span
  const sourceOffPage = offPageSpan && !data.spans.some((span) => span.id === offPageSpan.id)

  return (
    <TraceInspectorLayout
      title="Spans"
      pagination={
        <TablePagination
          canGoNext={data.nextPageToken.length > 0}
          canGoPrevious={canGoPrevious}
          goNext={onNextPage}
          goPrevious={onPreviousPage}
          pending={pending}
        />
      }
      navigation={
        <>
          {sourceOffPage ? (
            <div className="mb-2 border-b pb-2">
              <p className="px-4 py-2 text-xs text-muted-foreground lg:px-5">
                Selected from conversation
              </p>
              <SpanTreeRow
                span={offPageSpan}
                selected={selectedSpan?.id === offPageSpan.id}
                onClick={() => setSelectedOperationID(offPageSpan.id)}
              />
            </div>
          ) : null}
          {data.spans.length > 0 ? (
            data.spans.map((span) => (
              <SpanTreeRow
                key={span.id}
                span={span}
                selected={selectedSpan?.id === span.id}
                onClick={() => setSelectedOperationID(span.id)}
              />
            ))
          ) : (
            <div className="px-4 py-10 text-sm text-muted-foreground lg:px-5">No spans</div>
          )}
        </>
      }
    >
      <SpanDetailViewer
        trace={trace}
        span={selectedSpan}
        detail={detailQuery.data}
        onRetry={() => void detailQuery.refetch()}
        error={detailQuery.error ?? undefined}
        pending={detailQuery.isPending && detailQuery.fetchStatus !== "idle"}
      />
    </TraceInspectorLayout>
  )
}

function SpanTreeRow({
  span,
  selected,
  onClick,
}: {
  span: SpanListItem
  selected: boolean
  onClick: () => void
}) {
  return (
    <TraceInspectorRow
      label={span.displayName}
      icon={<SpanKindIcon span={span} />}
      selected={selected}
      onClick={onClick}
      depth={span.depth}
      duration={span.duration}
      tokens={span.totalTokens ?? undefined}
      id={span.spanId}
      hasError={span.hasError}
      timelineClass={spanTimelineClass(span)}
      durationPercent={span.durationPercent}
      offsetPercent={span.offsetPercent}
    />
  )
}

function SpanKindIcon({ span }: { span: SpanListItem }) {
  if (span.spanType === "model") {
    return <Brain className="size-4" />
  }

  if (span.spanType === "tool") {
    return <Wrench className="size-4" />
  }

  return <Route className="size-4" />
}

function SpanDetailViewer({
  trace,
  span,
  detail,
  error,
  pending,
  onRetry,
}: {
  trace?: TraceListItem
  span?: SpanListItem
  detail?: SpanDetailData
  onRetry: () => void
  error?: { message: string }
  pending: boolean
}) {
  const title = span?.displayName ?? (trace ? trace.traceId.slice(0, 8) : "Trace")
  let content = (
    <>
      {detail?.gap ? (
        <div className="mb-4">
          <ContentGapNotice gap={detail.gap} onRetry={onRetry} />
        </div>
      ) : null}
      <SpanJSONSections span={span} detail={detail} trace={trace} />
    </>
  )
  if (pending) content = <TraceContentSkeleton />
  if (error) {
    content = (
      <Alert variant="destructive">
        <CircleAlert aria-hidden="true" />
        <AlertDescription>{error.message}</AlertDescription>
      </Alert>
    )
  }

  return (
    <TraceInspectorDetail
      title={title}
      started={span?.startLabel ?? trace?.startedDate}
      duration={span ? span.duration : trace?.duration}
      tokens={span?.totalTokens ?? undefined}
    >
      {span &&
      span.spanType !== "agent" &&
      span.inputTokens !== null &&
      span.outputTokens !== null ? (
        <TraceTokenMeter
          segments={[
            {
              label: "Input",
              value: Math.max(span.inputTokens - (span.cachedInputTokens ?? 0), 0),
              displayValue: span.inputTokens,
              colorClass: "bg-chart-1",
            },
            ...(span.cachedInputTokens === null
              ? []
              : [{ label: "Cached", value: span.cachedInputTokens, colorClass: "bg-chart-3" }]),
            { label: "Output", value: span.outputTokens, colorClass: "bg-chart-4" },
          ]}
        />
      ) : null}
      {content}
    </TraceInspectorDetail>
  )
}

function SpanJSONSections({
  span,
  detail,
  trace,
}: {
  span?: SpanListItem
  detail?: SpanDetailData
  trace?: TraceListItem
}) {
  const searchParams = useSearchParams()
  const focusedSection =
    searchParams.get("span_id") === span?.spanId ? searchParams.get("section") : null
  React.useEffect(() => {
    if (!focusedSection || !detail) return
    const frame = requestAnimationFrame(() => {
      const panel = document.getElementById(`trace-payload-${focusedSection}`)
      panel?.scrollIntoView({ block: "start", behavior: "instant" })
      panel?.focus({ preventScroll: true })
    })
    return () => cancelAnimationFrame(frame)
  }, [focusedSection, detail])
  if (!span) {
    return (
      <div className="flex flex-col gap-5">
        <JSONPanel
          title="Trace"
          rows={[
            ["trace.id", trace?.traceId ?? ""],
            [trace?.subject.kind === "app" ? "app.name" : "agent.name", trace?.subject.name ?? ""],
            ["duration", trace?.duration ?? ""],
            ["spans", String(trace?.spanCount ?? 0)],
            ["tools", String(trace?.toolCount ?? 0)],
            ["models", String(trace?.modelCount ?? 0)],
            ["errors", String(trace?.errorCount ?? 0)],
          ]}
        />
      </div>
    )
  }

  const rows: [string, string][] = [
    [span.subject.kind === "app" ? "app.name" : "agent.name", span.subject.name],
    ["span.id", span.spanId],
    ["parent.id", span.parentSpanId || "root"],
    ["span.class", span.spanClass],
    ["kind", span.kind],
    ["status_code", span.statusCode],
    ["operation", span.displayName],
  ]
  const usage = [
    ["input_tokens", span.inputTokens],
    ["cached_input_tokens", span.cachedInputTokens],
    ["cached_write_tokens", span.cachedWriteTokens],
    ["output_tokens", span.outputTokens],
  ] as const
  for (const [name, value] of usage) {
    if (value !== null) rows.push([name, String(value)])
  }
  if (span.subject.kind === "agent") {
    rows.push(
      ["session.id", span.subject.sessionId],
      ["llm_finish_reason", span.llmFinishReason || ""]
    )
  } else {
    rows.push(["app.client_id", span.subject.clientID])
    if (span.apiKeyID) rows.push(["app.api_key_id", span.apiKeyID])
  }

  return (
    <div className="flex flex-col gap-5">
      {span.error ? (
        <TraceContentPanel title="Error" code={JSON.stringify({ error: span.error }, null, 2)} />
      ) : null}
      {detail?.payload.map((section) =>
        section.empty ? null : (
          <div
            key={section.key}
            id={`trace-payload-${section.key}`}
            tabIndex={-1}
            data-focused={focusedSection === section.key}
            className="scroll-mt-4 rounded-lg outline-none data-[focused=true]:border-2 data-[focused=true]:border-dashed data-[focused=true]:border-primary/40 data-[focused=true]:p-3"
          >
            <TraceContentPanel title={section.label} {...section.content} />
          </div>
        )
      )}
      <JSONPanel title="Usage" rows={rows} />
    </div>
  )
}

function RuntimeTelemetryContent({
  telemetryTab,
  telemetryPage,
  error,
  pagePending,
  onTabChange,
  canGoPrevious,
  onNextPage,
  onPreviousPage,
}: {
  telemetryTab: RuntimeTelemetryTab
  telemetryPage?: RuntimeTelemetryPage
  error?: { message: string }
  pagePending: boolean
  onTabChange: (tab: RuntimeTelemetryTab) => void
  canGoPrevious: boolean
  onNextPage: () => void
  onPreviousPage: () => void
}) {
  if (pagePending && !telemetryPage) {
    return <RuntimeTelemetrySkeleton telemetryTab={telemetryTab} />
  }

  if (error) {
    return (
      <Alert className="px-6" variant="destructive">
        <CircleAlert aria-hidden="true" />
        <AlertDescription>{error.message}</AlertDescription>
      </Alert>
    )
  }

  if (!telemetryPage) {
    return null
  }

  const pagination = {
    canGoNext: telemetryPage.nextPageToken.length > 0,
    canGoPrevious,
    goNext: onNextPage,
    goPrevious: onPreviousPage,
    pending: pagePending,
  }

  return (
    <Tabs
      value={telemetryTab}
      onValueChange={(value) => {
        if (value === "process" || value === "file" || value === "network") {
          onTabChange(value)
        }
      }}
      className="mt-4 flex h-full min-h-0 flex-col"
    >
      <TabsList className="overflow-auto overflow-y-hidden px-2">
        <TabsTrigger value="process" className="gap-2 px-4">
          <Cpu /> Process
        </TabsTrigger>
        <TabsTrigger value="file" className="gap-2 px-4">
          <HardDrive /> File
        </TabsTrigger>
        <TabsTrigger value="network" className="gap-2 px-4">
          <Network /> Network
        </TabsTrigger>
      </TabsList>
      <div className="min-h-0 flex-1 overflow-auto px-1 pt-4 pb-8">
        {telemetryPage.gap ? (
          <div className="mb-4">
            <ActivityGapNotice gap={telemetryPage.gap} />
          </div>
        ) : null}
        <TabsContent value="process">
          {telemetryPage.tab === "process" ? (
            <TelemetryTable
              columns={processTelemetryColumns}
              page={{
                rows: telemetryPage.events,
                emptyText: "No process events were recorded in this trace window.",
                pagination,
              }}
            />
          ) : null}
        </TabsContent>
        <TabsContent value="file">
          {telemetryPage.tab === "file" ? (
            <TelemetryTable
              columns={fileTelemetryColumns}
              page={{
                rows: telemetryPage.events,
                emptyText: "No file events were recorded in this trace window.",
                pagination,
              }}
            />
          ) : null}
        </TabsContent>
        <TabsContent value="network">
          {telemetryPage.tab === "network" ? (
            <TelemetryTable
              columns={networkTelemetryColumns}
              page={{
                rows: telemetryPage.events,
                emptyText: "No network events were recorded in this trace window.",
                pagination,
              }}
            />
          ) : null}
        </TabsContent>
      </div>
    </Tabs>
  )
}

function RuntimeTelemetrySkeleton({ telemetryTab }: { telemetryTab: RuntimeTelemetryTab }) {
  let table = <TelemetryTable columns={networkTelemetryColumns} />
  if (telemetryTab === "process") table = <TelemetryTable columns={processTelemetryColumns} />
  if (telemetryTab === "file") table = <TelemetryTable columns={fileTelemetryColumns} />

  return (
    <Tabs value={telemetryTab} className="mt-4 flex h-full min-h-0 flex-col">
      <TabsList className="overflow-auto overflow-y-hidden px-2">
        <TabsTrigger value="process" className="gap-2 px-4" disabled>
          <Cpu /> Process
        </TabsTrigger>
        <TabsTrigger value="file" className="gap-2 px-4" disabled>
          <HardDrive /> File
        </TabsTrigger>
        <TabsTrigger value="network" className="gap-2 px-4" disabled>
          <Network /> Network
        </TabsTrigger>
      </TabsList>
      <div className="min-h-0 flex-1 overflow-auto px-1 pt-4 pb-8">{table}</div>
    </Tabs>
  )
}

function spanTimelineClass(span: SpanListItem) {
  if (span.spanType === "model") {
    return "bg-chart-1"
  }

  if (span.spanType === "tool") {
    return "bg-chart-4"
  }

  if (span.spanType === "agent") {
    return "bg-primary"
  }

  return "bg-chart-2"
}

const eventOutcomeColumns: TelemetryTableColumn<{ action: string; event_time: string }>[] = [
  {
    key: "action",
    header: "Action",
    layout: { minWidth: 112, width: 112 },
    render: (event) => <ActionBadge action={event.action} />,
  },
  {
    key: "time",
    header: "Seen at",
    layout: { minWidth: 160, width: 160 },
    render: (event) => (
      <span className="text-sm text-muted-foreground">
        {formatRecentTimestamp(event.event_time)}
      </span>
    ),
  },
]

const processTelemetryColumns: TelemetryTableColumn<ProcessObservabilityEvent>[] = [
  {
    key: "process",
    header: "Process",
    layout: { minWidth: 144, contentMaxWidth: 256 },
    render: (event) => <TruncateCell value={event.process} />,
  },
  {
    key: "command",
    header: "Command",
    layout: { minWidth: 320, contentMaxWidth: 448 },
    render: (event) => <TruncateCell value={event.command_invocation || event.parent_process} />,
  },
  ...eventOutcomeColumns,
]

const fileTelemetryColumns: TelemetryTableColumn<FileObservabilityEvent>[] = [
  {
    key: "file",
    header: "File path accessed",
    layout: { minWidth: 320, contentMaxWidth: 448 },
    render: (event) => <TruncateCell value={event.file_path_accessed} />,
  },
  {
    key: "process",
    header: "Process",
    layout: { minWidth: 288, contentMaxWidth: 448 },
    render: (event) => <TruncateCell value={event.command_invocation || event.process} />,
  },
  ...eventOutcomeColumns,
]

const networkTelemetryColumns: TelemetryTableColumn<NetworkObservabilityEvent>[] = [
  {
    key: "domain",
    header: "Destination domain",
    layout: { minWidth: 208, contentMaxWidth: 320 },
    render: (event) => <TruncateCell value={event.destination_domain} />,
  },
  {
    key: "ip",
    header: "Destination IP",
    layout: { minWidth: 160, width: 160 },
    render: (event) => <TruncateCell value={event.destination_ip} />,
  },
  {
    key: "port",
    header: "Destination port",
    layout: { minWidth: 128, width: 128 },
    render: (event) => <TruncateCell value={event.destination_port.toString()} />,
  },
  {
    key: "protocol",
    header: "Protocol",
    layout: { minWidth: 128, width: 128 },
    render: (event) => <TruncateCell value={event.protocol} />,
  },
  ...eventOutcomeColumns,
]

function JSONPanel({ title, rows }: { title: string; rows: [string, string][] }) {
  return (
    <TraceContentPanel title={title} code={JSON.stringify(Object.fromEntries(rows), null, 2)} />
  )
}
