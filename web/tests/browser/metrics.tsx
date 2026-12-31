import { createRoot } from "react-dom/client"
import { SearchParamsContext } from "next/dist/shared/lib/hooks-client-context.shared-runtime"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { TooltipProvider } from "@/components/ui/tooltip"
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
  const series: DashboardWidget["series"] = []
  if (single) series.push({ name: "total", label: "Total", aggregation: "last" })
  if (!single && kind !== "table") {
    series.push(
      { name: "sent", label: "Sent", aggregation: "sum" },
      { name: "received", label: "Received", aggregation: "sum" }
    )
  }
  return {
    name: kind.replaceAll("_", "-"),
    title,
    kind,
    mode: single ? "latest" : "temporal",
    width: "half",
    data_revision: "1",
    series,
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
  revision: "6731f921-b6dd-4959-933c-90afc08b6ca2",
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
    points: [
      { at: from, values: [10, 20] },
      { at: to, values: [15, 5] },
    ],
    categories: [
      { label: "East", values: [75, 35].slice(0, widget.series.length) },
      { label: "West", values: [25, 10].slice(0, widget.series.length) },
    ],
    scatter: [
      { x: 1, y: 5, series: 0 },
      { x: 2, y: 3, series: 1 },
    ],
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
        <SearchParamsContext value={new URLSearchParams(window.location.search)}>
          <TooltipProvider>
            <AgentComputeView workspaceId="workspace" agentName="agent" createdAt={from} />
          </TooltipProvider>
        </SearchParamsContext>
      )}
    </QueryClientProvider>
  )
}
window.navigation.addEventListener("currententrychange", () => render(false))
window.addEventListener("widgets", () => render(true))
render(false)
