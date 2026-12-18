import { Suspense } from "react"
import { connection } from "next/server"
import { RememberRoute } from "@/data/route-memory"
import type { ListEventTrailEventsData } from "@/lib/gateway/client"
import { eventTrailQuerySchema, listOrganizationEventTrailEvents } from "@/data/event-trail"
import { EventTrailEvents } from "@/features/event-trail/event-trail-events"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { RequestError } from "@/components/request-error"
import { EventTrailFilters } from "@/features/event-trail/event-trail-filters"

export const metadata = { title: "Event trail" }

type Props = PageProps<"/orgs/[orgSlug]/event-trail">

export default function EventTrailPage(props: Props) {
  return (
    <div className="flex min-w-0 flex-1 flex-col">
      <AdministrationPageHeader title="Event trail" />
      <Suspense fallback={<EventTrailEvents />}>
        <EventTrail {...props} />
      </Suspense>
    </div>
  )
}

async function EventTrail({ params, searchParams }: Props) {
  await connection()
  const [{ orgSlug }, raw] = await Promise.all([params, searchParams])
  const parsed = eventTrailQuerySchema.safeParse(raw)
  const search = parsed.success ? parsed.data : eventTrailQuerySchema.parse({})
  const body = {
    filters: search.filters,
    limit: 50,
    page_token: search.page_token,
  } satisfies ListEventTrailEventsData["body"]
  const result = parsed.success
    ? await listOrganizationEventTrailEvents(orgSlug, body)
    : {
        error: {
          code: "invalid_request",
          message: "These event filters are invalid. Clear or change the filters to continue.",
        },
      }
  if (!result) return <AdministrationState kind="forbidden" />
  if (result.error) {
    return (
      <>
        <EventTrailFilters filters={body.filters} />
        <RequestError
          resetFilters={
            result.error.code === "invalid_request" || result.error.code === "invalid_time_range"
          }
          className="p-4 md:p-6"
          title="Could not load event trail"
          error={result.error}
        />
      </>
    )
  }

  return (
    <>
      <RememberRoute />
      <EventTrailEvents trail={{ ...result, filters: body.filters }} />
    </>
  )
}
