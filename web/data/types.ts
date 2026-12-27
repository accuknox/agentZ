import "server-only"

import type {
  LensApp,
  Agent,
  Sandbox,
  Error,
  McpGraphResponse,
  AppMcpGraphResponse,
  SecretWarning,
  ProcessObservabilityEvent,
  FileObservabilityEvent,
  NetworkObservabilityEvent,
  CapturedContentGap,
  ObservabilityGap,
} from "@/lib/gateway/client"

export type WorkspacePath = `/orgs/${string}/workspaces/${string}`

/** Page is one mapped list page. An empty nextPageToken marks the last page. */
export type Page<Key extends string, Item> =
  | ({ [key in Key]: Item[] } & { nextPageToken: string; error: undefined })
  | ({ [key in Key]?: undefined } & { nextPageToken?: undefined; error: Error })

export type ListAgentActionResponse<TAgent = Agent> = Page<"agents", TAgent>

export type LensSubject =
  | { kind: "agent"; name: string; sessionId?: string }
  | { kind: "app"; clientID: string; name: string; userID?: string }
  | {
      kind: "external-agent"
      clientID: string
      name: string
      providerKind: NonNullable<LensApp["agent_kind"]>
      sessionId?: string
    }

export type TraceSubject =
  | { kind: "agent"; name: string; sessionId: string }
  | Extract<LensSubject, { kind: "app" | "external-agent" }>

export type TraceListItem = {
  subject: TraceSubject
  traceId: string
  startedAt: string
  endedAt: string
  startedDate: string
  startedTime: string
  endedTime: string
  duration: string
  durationMs: number | null
  cumulativeDurationMs: number
  cumulativeDurationPercent: number
  waterfallDelayMs: number
  spanCount: number
  errorCount: number
  toolCount: number
  modelCount: number
  inputTokens: number | null
  outputTokens: number | null
  totalTokens: number | null
  tokenRatio: number
}

/** GatewayResult mirrors the generated SDK result for mapped reads. */
export type GatewayResult<T> = { data: T; error: undefined } | { data: undefined; error: Error }

/** FormState is what every mutation Server Action reports back to its form. */
export type FormState = { success: true; error?: undefined } | { success?: false; error?: Error }

export type TracePage = {
  traces: TraceListItem[]
  nextPageToken: string
  limit: number
}

export type TraceSessionFilterItem = {
  sessionId: string
  title: string
}

export type RuntimeTelemetryTab = "process" | "file" | "network"

export type RuntimeTelemetryPage = { nextPageToken: string; gap?: ObservabilityGap } & (
  | { tab: "process"; events: ProcessObservabilityEvent[] }
  | { tab: "file"; events: FileObservabilityEvent[] }
  | { tab: "network"; events: NetworkObservabilityEvent[] }
)

export type ProcessTelemetryRow = {
  process: string
  command: string
  action: string
  occurrences: number
  lastSeen: string
}

export type FileTelemetryRow = {
  filePath: string
  process: string
  action: string
  occurrences: number
  lastSeen: string
}

export type NetworkTelemetryRow = {
  destinationDomain: string
  destinationIP: string
  destinationPort: number
  protocol: string
  action: string
  occurrences: number
  lastSeen: string
}

export type TelemetrySummary = {
  chart: EventsChartData
  nextPageToken: string
  gap?: ObservabilityGap
} & (
  | { tab: "process"; rows: ProcessTelemetryRow[] }
  | { tab: "file"; rows: FileTelemetryRow[] }
  | { tab: "network"; rows: NetworkTelemetryRow[] }
)

export type EventsChartPoint = {
  label: string
  count: number
}

export type EventsChartData = {
  points: EventsChartPoint[]
  total: number
}

export type McpGraphData = McpGraphResponse | AppMcpGraphResponse

export type SpanListItem = {
  id: number
  subject: TraceSubject
  traceId: string
  spanId: string
  parentSpanId: string
  startLabel: string
  endLabel: string
  duration: string | undefined
  durationMs: number | null
  displayName: string
  spanClass: string
  kind: string
  statusCode: string
  llmFinishReason?: string
  apiKeyID: string
  hasError: boolean
  error: string
  spanType: "agent" | "model" | "tool" | "span"
  depth: number
  inputTokens: number | null
  cachedInputTokens: number | null
  cachedWriteTokens: number | null
  outputTokens: number | null
  totalTokens: number | null
  offsetPercent: number
  durationPercent: number
}

export type SpanPage = {
  spans: SpanListItem[]
  nextPageToken: string
}

export type SpanDetailPayloadSection = {
  key: string
  label: string
  content: { code: string } | { text: string }
  empty: boolean
}

export type SpanDetailData = {
  span: SpanListItem
  payload: SpanDetailPayloadSection[]
  gap?: CapturedContentGap
}

export type ListSandboxActionResponse = Page<"sandboxes", Sandbox>

export type PutSecretFormState = FormState & {
  warning?: SecretWarning
}

export type PutSecretFormAction = (
  agentName: string,
  state: PutSecretFormState,
  formData: FormData
) => Promise<PutSecretFormState>

export type DeleteSecretFormAction = (
  agentName: string,
  state: FormState,
  formData: FormData
) => Promise<FormState>

export type CreateAPIKeyFormState = {
  error?: Error
  key?: {
    id: string
    name: string | null
    secret: string
  }
}

export type ProviderModelItem = {
  chef: string
  chefSlug: string
  contextLimit?: number
  id: string
  modelID: string
  name: string
  providerID: string
  variants?: string[]
}

export type WorkflowActionScope = {
  basePath: string
  workspaceId: string
}
