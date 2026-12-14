import "server-only"

import { privateCall, serverCall } from "./gateway"
import { allPages } from "@/lib/gateway/call"
import { cacheLife, cacheTag } from "next/cache"
import {
  getDashboard,
  listDashboards,
  queryDashboard,
  type Dashboard,
  type DashboardSummary,
  type Error,
} from "@/lib/gateway/client"
import { dashboardTag, workspaceDashboardsTag } from "@/data/cache"

export async function listDashboardsCachedQuery(
  workspaceId: string
): Promise<
  { dashboards: DashboardSummary[]; error: undefined } | { dashboards: undefined; error: Error }
> {
  "use cache: private"
  cacheLife("minutes")
  cacheTag(workspaceDashboardsTag(workspaceId))
  const call = privateCall(workspaceId)
  const { data, error } = await allPages(
    ({ page_token }) => listDashboards({ ...call, query: { page_token } }),
    (page) => page.dashboards
  )
  return error ? { dashboards: undefined, error } : { dashboards: data, error: undefined }
}

export async function getDashboardCachedQuery(
  workspaceId: string,
  agentName: string,
  dashboardName: string
): Promise<{ dashboard: Dashboard; error: undefined } | { dashboard: undefined; error: Error }> {
  "use cache: private"
  cacheLife("minutes")
  cacheTag(dashboardTag(agentName, dashboardName), workspaceDashboardsTag(workspaceId))
  const { data, error } = await getDashboard({
    ...privateCall(workspaceId),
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
  maxPoints: number
) {
  return queryDashboard({
    ...serverCall(workspaceId),
    path: { agentName, dashboardName },
    body: { from, to, max_points: maxPoints },
  })
}
