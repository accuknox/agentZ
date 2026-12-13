import "server-only"

import { privateCall, serverCall } from "./gateway"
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
  const dashboards: DashboardSummary[] = []
  let pageToken: string | undefined
  // A Workspace can contain more than one Agent, so its dashboard list can span pages.
  do {
    const { data, error } = await listDashboards({
      ...privateCall(workspaceId),
      query: pageToken ? { page_token: pageToken } : undefined,
    })
    if (error) return { dashboards: undefined, error }
    dashboards.push(...data.dashboards)
    pageToken = data.next_page_token || undefined
  } while (pageToken)

  return { dashboards, error: undefined }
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
