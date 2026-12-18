import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { AgentComputeView } from "@/features/agents/agent-compute"
import { dashboardGridClass } from "@/features/dashboards/dashboard-skeleton"
import { DashboardWidgetCard } from "@/features/dashboards/dashboard-view"
import { client } from "@/lib/gateway/client/client.gen"
import type {
  DashboardWidget,
  DashboardWidgetKind,
  DashboardWidgetQueryResult,
} from "@/lib/gateway/client"

client.setConfig({ baseUrl: "https://fixture.test", fetch: window.fetch.bind(window) })
const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
const root = createRoot(document.querySelector("main")!)
const to = "2026-03-21T18:00:00Z"
const from = "2026-03-21T12:00:00Z"
function widget(kind: DashboardWidgetKind, title: string): DashboardWidget {
  const single = ["pie", "funnel", "horizontal_funnel", "sankey", "gauge"].includes(kind)
  return {
    name: kind.replaceAll("_", "-"),
    title,
    kind,
    mode: single ? "latest" : "temporal",
    width: "half",
    data_revision: "1",
    series:
      kind === "table"
        ? []
        : single
          ? [
              {
                name: "total",
                label: kind === "gauge" ? "Utilization (%)" : "Total",
                aggregation: "last",
              },
            ]
          : [
              { name: "sent", label: "Sent", aggregation: "sum" },
              { name: "received", label: "Received", aggregation: "sum" },
            ],
    columns:
      kind === "table"
        ? [
            { name: "name", label: "Name", type: "text", sortable: true },
            { name: "value", label: "Value", type: "number", sortable: true },
          ]
        : [],
    axes:
      kind === "scatter"
        ? { x: { label: "Size", unit: "KB" }, y: { label: "Latency", unit: "ms" } }
        : undefined,
    ...(kind === "gauge" && { minimum: 0, maximum: 100 }),
    thresholds: [],
  }
}
const dashboard = {
  name: "demo",
  title: "Demo",
  agent_name: "agent",
  created_at: from,
  widgets: [
    widget("line", "Messages per minute"),
    widget("area", "Request volume"),
    widget("step", "Queued requests"),
    widget("pie", "Regions"),
    widget("bar", "Messages"),
    widget("horizontal_grouped_bar", "Tool usage"),
    widget("funnel", "Conversion"),
    widget("horizontal_funnel", "Sessions"),
    widget("scatter", "Latency by size"),
    widget("sankey", "Routing"),
    widget("gauge", "Capacity"),
    widget("table", "Recent runs"),
  ],
}
function result(widget: DashboardWidget): DashboardWidgetQueryResult {
  return {
    kind: widget.kind,
    widget_name: widget.name,
    data_revision: "1",
    status: "ok",
    points: Array.from({ length: 48 }, (_, i) => ({
      at: new Date(Date.parse(from) + i * 450000).toISOString(),
      values: [
        100 + Math.sin(i / 4) * 24 + i * 1.8 + Math.cos(i) * 8,
        50 + Math.cos(i / 6) * 20 + i * 1.5,
      ],
    })),
    categories: (widget.kind.includes("funnel")
      ? ["Opened", "Started", "Reviewed", "Completed"]
      : ["East", "West", "North", "South"]
    ).map((label, i) => ({
      label,
      values: [100 - i * 19, 68 - i * 17].slice(0, widget.series.length),
    })),
    scatter: Array.from({ length: 100 }, (_, i) => ({
      x: i,
      y: i + Math.sin(i) * 30 + 30,
      series: i % 2,
    })),
    sankey_nodes: [{ name: "Agent" }, { name: "API" }, { name: "Tools" }],
    sankey_links: [
      { source: 0, target: 1, value: 35 },
      { source: 0, target: 2, value: 65 },
    ],
    value: 72,
  }
}
function render(widgetsVisible: boolean) {
  root.render(
    <QueryClientProvider client={queryClient}>
      {widgetsVisible ? (
        <div className={dashboardGridClass}>
          {dashboard.widgets.map((widget) => (
            <DashboardWidgetCard
              key={widget.name}
              dashboard={dashboard}
              widget={widget}
              from={from}
              to={to}
              result={result(widget)}
              pending={false}
              workspaceId="workspace"
              workspacePath="/workspace"
            />
          ))}
        </div>
      ) : (
        <AgentComputeView workspaceId="workspace" agentName="agent" createdAt={from} />
      )}
    </QueryClientProvider>
  )
}
window.addEventListener("widgets", () => render(true))
render(false)
