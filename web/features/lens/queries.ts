import {
  getAppMcpGraph,
  getAppOperation,
  getAppTraceChart,
  getMcpGraph,
  getSpanDetail,
  listAppSpans,
  listAppTraces,
  listFileObservability,
  listFileObservabilitySummary,
  listNetworkObservability,
  listNetworkObservabilitySummary,
  listProcessObservability,
  listProcessObservabilitySummary,
  listSpans,
  listTraceSessions,
  type AppPayload,
  type AppSpan,
  type AppTrace,
  type CapturedContentGap,
  type FileObservabilityEventAggregated,
  type GetMcpGraphData,
  type ListSpansData,
  type ListTraceSessionsData,
  type NetworkObservabilityEventAggregated,
  type ObservabilityGap,
  type ProcessObservabilityEventAggregated,
  type Span,
  type TraceSession,
} from "@/lib/gateway/client"
import type { GatewayCall } from "@/lib/gateway/call"
import type {
  EventsChartData,
  EventsChartPoint,
  GatewayResult,
  LensSubject,
  SpanPage,
  TracePage,
  McpGraphData,
  RuntimeTelemetryPage,
  RuntimeTelemetryTab,
  SpanDetailData,
  SpanDetailPayloadSection,
  SpanListItem,
  TelemetrySummary,
  TraceListItem,
  TraceSubject,
} from "@/data/types"
import { dayjs, formatDurationMs, formatRecentTimestamp } from "@/lib/format"
import { readToolContent, readTraceRecording } from "@/lib/trace-recording"

const maxChartPoints = 25
const chartSourceLimit = 100
const maxTelemetryChartPoints = 5
const chartLabel = "MMM D, h:mm A"

function appQuery(subject: Exclude<TraceSubject | LensSubject, { kind: "agent" }>) {
  return {
    session_id: subject.kind === "external-agent" ? subject.sessionId : undefined,
    user_id: subject.kind === "app" ? subject.userID : undefined,
  }
}

export async function listTraces(
  subject: TraceSubject,
  query: ListTraceSessionsData["query"] | undefined,
  call: GatewayCall
): Promise<GatewayResult<TracePage>> {
  const result =
    subject.kind === "agent"
      ? await listTraceSessions({
          ...call,
          path: { agentName: subject.name, sessionID: subject.sessionId },
          query,
        })
      : await listAppTraces({
          ...call,
          path: { clientID: subject.clientID },
          query: { ...query, ...appQuery(subject) },
        })
  if (result.error) return { data: undefined, error: result.error }
  const traces = "traces" in result.data ? result.data.traces : result.data.trace_sessions
  return {
    data: {
      traces: traceListItems(traces, subject),
      nextPageToken: result.data.next_page_token,
      limit: query?.limit ?? 25,
    },
    error: undefined,
  }
}

/** findTrace scans list pages for an exact trace because the list API has no trace filter. */
export async function findTrace(
  subject: TraceSubject,
  traceID: string,
  call: GatewayCall
): Promise<GatewayResult<TraceListItem>> {
  let pageToken: string | undefined
  do {
    const result = await listTraces(subject, { limit: 100, page_token: pageToken }, call)
    if (result.error) return result
    const trace = result.data.traces.find((trace) => trace.traceId === traceID)
    if (trace) return { data: trace, error: undefined }
    pageToken = result.data.nextPageToken || undefined
  } while (pageToken)
  return {
    data: undefined,
    error: { code: "not_found", message: "No Lens recording was found for this trace." },
  }
}

export async function getTraceChart(
  subject: TraceSubject,
  query: ListTraceSessionsData["query"] | undefined,
  call: GatewayCall
): Promise<GatewayResult<EventsChartData>> {
  if (subject.kind !== "agent") {
    const result = await getAppTraceChart({
      ...call,
      path: { clientID: subject.clientID },
      query: { ...query, ...appQuery(subject) },
    })
    if (result.error) return { data: undefined, error: result.error }
    return {
      data: {
        points: result.data.points.map((point) => ({
          label: dayjs(point.time).format(chartLabel),
          count: point.count,
        })),
        total: result.data.points.reduce((total, point) => total + point.count, 0),
      },
      error: undefined,
    }
  }
  const result = await listTraceSessions({
    ...call,
    path: { agentName: subject.name, sessionID: subject.sessionId },
    query: { ...query, limit: chartSourceLimit },
  })
  if (result.error) return { data: undefined, error: result.error }
  return {
    data: {
      points: traceChartPoints(result.data.trace_sessions),
      total: result.data.trace_sessions.length,
    },
    error: undefined,
  }
}

async function spanPage(
  subject: TraceSubject,
  traceID: string,
  query: ListSpansData["query"],
  call: GatewayCall
) {
  return subject.kind === "agent"
    ? await listSpans({
        ...call,
        path: { agentName: subject.name, sessionID: subject.sessionId, traceID },
        query,
      })
    : await listAppSpans({ ...call, path: { clientID: subject.clientID, traceID }, query })
}

export async function listTraceSpans(
  subject: TraceSubject,
  traceID: string,
  pageToken: string | undefined,
  call: GatewayCall
): Promise<GatewayResult<SpanPage>> {
  const result = await spanPage(subject, traceID, { limit: 50, page_token: pageToken }, call)
  if (result.error) return { data: undefined, error: result.error }
  const spans: (Span | AppSpan)[] = result.data.spans
  return {
    data: {
      spans: spanListItems(spans, subject),
      nextPageToken: result.data.next_page_token,
    },
    error: undefined,
  }
}

/** listTraceRecording reads one bounded page of captured activity. */
export async function listTraceRecording(
  subject: TraceSubject,
  traceID: string,
  pageToken: string | undefined,
  call: GatewayCall
) {
  const query = { limit: 50, page_token: pageToken, include_recording: true }
  const result = await spanPage(subject, traceID, query, call)
  if (result.error) return { data: undefined, error: result.error }
  return {
    data: {
      steps: readTraceRecording(result.data.recording),
      gaps: result.data.recording.flatMap(({ gap }) => gap ?? []),
      nextPageToken: result.data.next_page_token,
    },
    error: undefined,
  }
}

export type SpanRef = {
  subject: TraceSubject
  traceID: string
  spanID: string
  operationID: number
}

export async function readSpanDetail(
  { subject, traceID, spanID, operationID }: SpanRef,
  call: GatewayCall
): Promise<GatewayResult<SpanDetailData>> {
  let span: Span | AppSpan
  let payload: AppPayload
  let toolError = "null"
  let gap: CapturedContentGap | undefined
  if (subject.kind !== "agent") {
    const result = await getAppOperation({
      ...call,
      path: { clientID: subject.clientID, operationID },
    })
    if (result.error) return { data: undefined, error: result.error }
    span = result.data.span
    payload = result.data.payload
    toolError = result.data.tool_error
    gap = result.data.gap
  } else {
    const result = await getSpanDetail({
      ...call,
      path: { agentName: subject.name, sessionID: subject.sessionId, traceID, spanID },
    })
    if (result.error) return { data: undefined, error: result.error }
    span = result.data.span
    gap = result.data.gap
    const json = (value: unknown) => JSON.stringify(value, null, 2)
    payload = {
      input_messages: json(result.data.payload.input_messages),
      output_messages: json(result.data.payload.output_messages),
      tool_arguments: json(result.data.payload.tool_arguments),
      tool_result: json(result.data.payload.tool_result),
    }
  }
  const durationMs = span.duration_ns === null ? null : span.duration_ns / 1_000_000
  return {
    data: {
      span: spanListItem(span, subject, {
        offsetPercent: 0,
        durationMs,
        durationPercent: 100,
        depth: span.parent_span_id ? 1 : 0,
      }),
      payload: [
        payloadSection("input_messages", "Input", payload.input_messages),
        payloadSection("output_messages", "Output", payload.output_messages),
        payloadSection("tool_arguments", "Tool arguments", payload.tool_arguments, "arguments"),
        payloadSection("tool_result", "Tool result", payload.tool_result, "result"),
        payloadSection("tool_error", "Tool error", toolError, "error"),
      ],
      gap,
    },
    error: undefined,
  }
}

export async function readMcpGraph(
  subject: LensSubject,
  query: GetMcpGraphData["query"],
  call: GatewayCall
): Promise<GatewayResult<McpGraphData>> {
  // MCP endpoints aggregate inclusive UTC dates. Other Lens APIs use timestamps.
  const dates = {
    ...query,
    from: dayjs.utc(query.from).format("YYYY-MM-DD"),
    to: dayjs.utc(query.to).format("YYYY-MM-DD"),
  }
  const result =
    subject.kind !== "agent"
      ? await getAppMcpGraph({
          ...call,
          path: { clientID: subject.clientID },
          query: { ...dates, ...appQuery(subject) },
        })
      : await getMcpGraph({ ...call, path: { agentName: subject.name }, query: dates })
  if (result.error) return { data: undefined, error: result.error }
  return { data: result.data, error: undefined }
}

type TelemetryQuery = {
  agentName: string
  from: string
  to: string
  pageToken?: string
}

function telemetryRequest({ agentName, from, to, pageToken }: TelemetryQuery) {
  return {
    path: { agentName },
    query: {
      limit: 25,
      page_token: pageToken,
      event_time_after: isoDateTimeParam(from),
      event_time_before: isoDateTimeParam(to),
    },
  }
}

/** listTelemetryEvents pages the raw runtime events recorded during a trace. */
export async function listTelemetryEvents(
  tab: RuntimeTelemetryTab,
  query: TelemetryQuery,
  call: GatewayCall
): Promise<GatewayResult<RuntimeTelemetryPage>> {
  const request = { ...call, ...telemetryRequest(query) }
  if (tab === "process") {
    const result = await listProcessObservability(request)
    if (result.error) return { data: undefined, error: result.error }
    return { data: { tab, ...telemetryPage(result.data) }, error: undefined }
  }
  if (tab === "file") {
    const result = await listFileObservability(request)
    if (result.error) return { data: undefined, error: result.error }
    return { data: { tab, ...telemetryPage(result.data) }, error: undefined }
  }
  const result = await listNetworkObservability(request)
  if (result.error) return { data: undefined, error: result.error }
  return { data: { tab, ...telemetryPage(result.data) }, error: undefined }
}

function telemetryPage<Event>(page: {
  events: Event[]
  next_page_token: string
  gap?: ObservabilityGap
}) {
  return { events: page.events, nextPageToken: page.next_page_token, gap: page.gap }
}

/** listTelemetrySummary reads one page of aggregated runtime telemetry and its chart. */
export async function listTelemetrySummary(
  tab: RuntimeTelemetryTab,
  query: TelemetryQuery,
  call: GatewayCall
): Promise<GatewayResult<TelemetrySummary>> {
  const request = { ...call, ...telemetryRequest(query) }
  if (tab === "process") {
    const result = await listProcessObservabilitySummary(request)
    if (result.error) return { data: undefined, error: result.error }
    const rows = result.data.events.map(processRow)
    return { data: { tab, rows, ...summaryPage(result.data) }, error: undefined }
  }
  if (tab === "file") {
    const result = await listFileObservabilitySummary(request)
    if (result.error) return { data: undefined, error: result.error }
    const rows = result.data.events.map(fileRow)
    return { data: { tab, rows, ...summaryPage(result.data) }, error: undefined }
  }
  const result = await listNetworkObservabilitySummary(request)
  if (result.error) return { data: undefined, error: result.error }
  const rows = result.data.events.map(networkRow)
  return { data: { tab, rows, ...summaryPage(result.data) }, error: undefined }
}

function summaryPage(page: {
  events: { last_seen: string; occurrences: number }[]
  next_page_token: string
  gap?: ObservabilityGap
}) {
  return {
    chart: telemetryChart(page.events),
    nextPageToken: page.next_page_token,
    gap: page.gap,
  }
}

function processRow(event: ProcessObservabilityEventAggregated) {
  return {
    process: event.process,
    command: event.command_invocation || event.parent_process,
    action: event.action,
    occurrences: event.occurrences,
    lastSeen: formatRecentTimestamp(event.last_seen),
  }
}

function fileRow(event: FileObservabilityEventAggregated) {
  return {
    filePath: event.file_path_accessed,
    process: event.command_invocation || event.process,
    action: event.action,
    occurrences: event.occurrences,
    lastSeen: formatRecentTimestamp(event.last_seen),
  }
}

function networkRow(event: NetworkObservabilityEventAggregated) {
  return {
    destinationDomain: event.destination_domain || "",
    destinationIP: event.destination_ip,
    destinationPort: event.destination_port,
    protocol: event.protocol,
    action: event.action,
    occurrences: event.occurrences,
    lastSeen: formatRecentTimestamp(event.last_seen),
  }
}

function telemetryChart(events: { last_seen: string; occurrences: number }[]): EventsChartData {
  if (!events.length) return { points: [], total: 0 }
  const times = events.map((event) => dayjs(event.last_seen).valueOf())
  const from = Math.min(...times)
  const totalMs = Math.max(...times) - from
  const total = events.reduce((sum, event) => sum + event.occurrences, 0)
  if (totalMs === 0)
    return { points: [{ label: dayjs(from).format(chartLabel), count: total }], total }

  const bucketMs = totalMs / maxTelemetryChartPoints
  const buckets = new Map<number, number>()
  for (const event of events) {
    const offsetMs = dayjs(event.last_seen).valueOf() - from
    const bucket = Math.min(Math.floor(offsetMs / bucketMs), maxTelemetryChartPoints - 1)
    buckets.set(bucket, (buckets.get(bucket) ?? 0) + event.occurrences)
  }
  const sorted = [...buckets].sort(([left], [right]) => left - right)
  const points = sorted.flatMap(([index, count]) => {
    if (count === 0) return []
    const start = dayjs(from + index * bucketMs)
    const end = start.add(bucketMs)
    const label = start.isSame(end, "day")
      ? start.format(chartLabel)
      : `${start.format("MMM D")} - ${end.format("MMM D")}`
    return [{ label, count }]
  })
  return { points, total }
}

function traceChartPoints(traces: readonly TraceSession[]): EventsChartPoint[] {
  const minuteBuckets = new Map<number, number>()
  for (const trace of traces) {
    const minuteMs = dayjs(trace.started_at).startOf("minute").valueOf()
    minuteBuckets.set(minuteMs, (minuteBuckets.get(minuteMs) ?? 0) + 1)
  }
  return [...minuteBuckets.entries()]
    .sort(([left], [right]) => left - right)
    .slice(0, maxChartPoints)
    .map(([minuteMs, count]) => ({ label: dayjs(minuteMs).format(chartLabel), count }))
}

function traceListItems(
  traces: readonly (TraceSession | AppTrace)[],
  subject: TraceSubject
): TraceListItem[] {
  const totalDurationMs = traces.reduce(
    (total, trace) => total + (trace.duration_ns ?? 0) / 1_000_000,
    0
  )
  let cumulativeDurationMs = 0
  return traces.map((trace, index) => {
    const startedAt = dayjs(trace.started_at)
    const endedAt = dayjs(trace.ended_at)
    const totalTokens =
      trace.input_tokens === null || trace.output_tokens === null
        ? null
        : trace.input_tokens + trace.output_tokens
    const durationMs = trace.duration_ns === null ? null : trace.duration_ns / 1_000_000
    cumulativeDurationMs += durationMs ?? 0

    return {
      subject,
      traceId: trace.trace_id,
      startedAt: trace.started_at,
      endedAt: trace.ended_at,
      startedDate: startedAt.isValid()
        ? formatRecentTimestamp(trace.started_at, "MMM D, YYYY")
        : trace.started_at,
      startedTime: startedAt.isValid() ? startedAt.format("h:mm A") : trace.started_at,
      endedTime: endedAt.isValid() ? endedAt.format("h:mm A") : trace.ended_at,
      duration: durationMs === null ? "_" : formatDurationMs(durationMs),
      durationMs,
      cumulativeDurationMs,
      cumulativeDurationPercent:
        totalDurationMs === 0 ? 0 : (cumulativeDurationMs / totalDurationMs) * 100,
      waterfallDelayMs: index * 70,
      spanCount: trace.span_count,
      errorCount: trace.error_count,
      toolCount: trace.tool_count,
      modelCount: trace.model_count,
      inputTokens: trace.input_tokens,
      outputTokens: trace.output_tokens,
      totalTokens,
      tokenRatio:
        totalTokens === null || totalTokens === 0 || trace.output_tokens === null
          ? 0
          : trace.output_tokens / totalTokens,
    }
  })
}

function spanListItems(spans: (Span | AppSpan)[], subject: TraceSubject): SpanListItem[] {
  if (spans.length === 0) return []
  const times = spans.flatMap((span) => [
    dayjs(span.start_time).valueOf(),
    dayjs(span.end_time).valueOf(),
  ])
  const traceStartMs = Math.min(...times)
  const traceDurationMs = Math.max(Math.max(...times) - traceStartMs, 0)
  const byID = new Map(spans.map((span) => [span.span_id, span]))

  return spans.map((span) => {
    const durationMs = span.duration_ns === null ? null : span.duration_ns / 1_000_000
    const offsetMs = Math.max(dayjs(span.start_time).valueOf() - traceStartMs, 0)
    let depth = 0
    let parent = byID.get(span.parent_span_id)
    while (parent && depth < 4) {
      depth++
      parent = byID.get(parent.parent_span_id)
    }
    return spanListItem(span, subject, {
      offsetPercent: percent(offsetMs, traceDurationMs),
      durationMs,
      durationPercent: durationMs === null ? 0 : percent(durationMs, traceDurationMs),
      depth,
    })
  })
}

function spanListItem(
  span: Span | AppSpan,
  subject: TraceSubject,
  timing: Pick<SpanListItem, "offsetPercent" | "durationMs" | "durationPercent" | "depth">
): SpanListItem {
  const { durationMs } = timing
  return {
    ...timing,
    id: span.id,
    subject,
    traceId: span.trace_id,
    spanId: span.span_id,
    parentSpanId: span.parent_span_id,
    startLabel: formatRecentTimestamp(span.start_time),
    endLabel: formatRecentTimestamp(span.end_time),
    duration: durationMs === null ? undefined : formatDurationMs(durationMs),
    displayName: operationLabel(span),
    spanClass: span.span_class,
    kind: span.kind,
    statusCode: span.status_code,
    llmFinishReason: "llm_finish_reason" in span ? span.llm_finish_reason : undefined,
    apiKeyID: "api_key_id" in span ? span.api_key_id : "",
    hasError:
      span.status_code === "ERROR" || span.error_type.length > 0 || span.error_message.length > 0,
    error: span.error_message,
    spanType: spanType(span),
    inputTokens: span.input_tokens,
    cachedInputTokens: span.cached_input_tokens,
    cachedWriteTokens: span.cached_write_tokens,
    outputTokens: span.output_tokens,
    totalTokens:
      span.input_tokens === null || span.output_tokens === null
        ? null
        : span.input_tokens + span.output_tokens,
    durationPercent: Math.max(
      timing.durationPercent,
      durationMs !== null && durationMs > 0 ? 0.5 : 0
    ),
  }
}

function payloadSection(
  key: string,
  label: string,
  json: string,
  toolKind?: "arguments" | "result" | "error"
): SpanDetailPayloadSection {
  const tool = toolKind && readToolContent(json, toolKind)
  const content = tool?.format === "text" ? { text: tool.text } : { code: json }
  return { key, label, content, empty: json === "null" || json === "[]" || json === "{}" }
}

function operationLabel(span: Span | AppSpan) {
  if (span.operation_name === "observe_context") return "Copilot Studio context"
  if (span.operation_name === "invoke_agent") return "Agent run"
  if (span.tool_name) return span.tool_name
  if (span.model) return "Model call"
  return span.operation_name || span.name
}

function spanType(span: Span | AppSpan): SpanListItem["spanType"] {
  if (span.operation_name === "invoke_agent") return "agent"
  if (span.tool_name) return "tool"
  if (span.model) return "model"
  return "span"
}

function percent(value: number, total: number) {
  return total <= 0 ? 0 : (value / total) * 100
}

function isoDateTimeParam(value: string) {
  const date = dayjs(value)
  return date.isValid() ? date.toISOString() : value
}
