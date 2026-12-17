import "server-only"

import { inArray, sql } from "drizzle-orm"
import { z } from "zod"
import { getDB, schema } from "@/db"
import { resolveOrganizationSlug } from "@/data/organizations"
import type { EventsChartData } from "@/data/types"
import { resolveWorkspace } from "@/data/workspaces"
import {
  listEventTrailEvents,
  type EventTrailEvent,
  type ListEventTrailEventsData,
} from "@/lib/gateway/client"
import {
  zEventTrailFilter,
  zEventTrailFilterField,
  zPageTokenQuery,
} from "@/lib/gateway/client/zod.gen"
import { dayjs } from "@/lib/format"
import { serverCall } from "@/data/gateway"

const chartSourceLimit = 100
const maxChartPoints = 25

export const eventTrailCutoff = sql`now() - 30 * interval '24 hours'`

export const eventTrailQuerySchema = z.object({
  filters: z
    .string()
    .transform((value, ctx) => {
      try {
        return JSON.parse(value)
      } catch {
        ctx.issues.push({ code: "custom", input: value, message: "Invalid event filters" })
        return z.NEVER
      }
    })
    .pipe(z.array(zEventTrailFilter))
    .optional()
    .default(() => {
      const now = dayjs()
      return [
        {
          field: zEventTrailFilterField.enum.created_at,
          values: [
            now.subtract(24, "hour").startOf("day").toISOString(),
            now.endOf("day").toISOString(),
          ],
        },
      ]
    }),
  page_token: zPageTokenQuery.optional(),
  token_stack: z.string().optional(),
})

async function getEventTrailActorImages(actorIds: string[]) {
  if (!actorIds.length) return {}

  const users = await getDB()
    .select({ id: schema.users.id, image: schema.users.image })
    .from(schema.users)
    .where(inArray(schema.users.id, actorIds))

  return Object.fromEntries(users.flatMap((user) => (user.image ? [[user.id, user.image]] : [])))
}

async function loadEventTrail(
  body: ListEventTrailEventsData["body"],
  call: ReturnType<typeof serverCall>
) {
  const [page, chart] = await Promise.all([
    listEventTrailEvents({ body, ...call }),
    listEventTrailEvents({
      body: { filters: body.filters, limit: chartSourceLimit },
      ...call,
    }),
  ])
  if (page.error) {
    return { error: page.error }
  }

  return {
    actorImages: await getEventTrailActorImages(
      page.data.filter_options.actors.flatMap((actor) => (actor.id ? [actor.id] : []))
    ),
    chart: chart.data ? eventTrailChart(chart.data.events) : undefined,
    chartError: chart.error,
    eventTrail: page.data,
    error: undefined,
  }
}

export async function listOrganizationEventTrailEvents(
  orgSlug: string,
  body: ListEventTrailEventsData["body"]
) {
  const scope = await resolveOrganizationSlug(orgSlug)
  if (scope.kind !== "ready" || !scope.organization.superadmin) {
    return
  }

  return loadEventTrail(body, serverCall(undefined, scope.organization.id))
}

export async function listWorkspaceEventTrailEvents(
  orgSlug: string,
  workspaceSlug: string,
  body: ListEventTrailEventsData["body"]
) {
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (
    scope.kind !== "ready" ||
    (!scope.scope.organization.superadmin && !scope.workspace.capabilities.administer)
  ) {
    return
  }

  return loadEventTrail(body, serverCall(scope.workspace.id, scope.scope.organization.id))
}

function eventTrailChart(events: EventTrailEvent[]): EventsChartData {
  const buckets = new Map<number, number>()
  for (const event of events) {
    const minute = dayjs(event.created_at).startOf("minute").valueOf()
    buckets.set(minute, (buckets.get(minute) ?? 0) + 1)
  }

  return {
    points: [...buckets.entries()]
      .sort(([left], [right]) => left - right)
      .slice(0, maxChartPoints)
      .map(([minute, count]) => ({
        label: dayjs(minute).format("MMM D, h:mm A"),
        count,
      })),
    total: events.length,
  }
}
