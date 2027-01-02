import "server-only"

import { serverCall } from "./gateway"
import { allPages } from "@/lib/gateway/call"
import {
  getDashboard,
  listDashboards,
  queryDashboard,
  type Dashboard,
  type DashboardSummary,
  type Error,
} from "@/lib/gateway/client"

export async function listDashboardsQuery(
  workspaceId: string
): Promise<
  { dashboards: DashboardSummary[]; error: undefined } | { dashboards: undefined; error: Error }
> {
  const call = serverCall(workspaceId)
  const { data, error } = await allPages(
    ({ page_token }) => listDashboards({ ...call, query: { page_token } }),
    (page) => page.dashboards
  )
  return error ? { dashboards: undefined, error } : { dashboards: data, error: undefined }
}

export async function getDashboardQuery(
  workspaceId: string,
  agentName: string,
  dashboardName: string
): Promise<{ dashboard: Dashboard; error: undefined } | { dashboard: undefined; error: Error }> {
  const { data, error } = await getDashboard({
    ...serverCall(workspaceId),
    path: { agentName, dashboardName },
  })
  return error ? { dashboard: undefined, error } : { dashboard: data, error: undefined }
}

export function queryDashboardInitial(
  workspaceId: string,
  agentName: string,
  dashboardName: string,
  from: string,
  to: string,
  revision: string,
  maxPoints: number
) {
  return queryDashboard({
    ...serverCall(workspaceId),
    path: { agentName, dashboardName },
    query: { revision },
    body: { from, to, max_points: maxPoints },
  })
}
