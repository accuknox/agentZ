import { AdministrationState } from "@/components/administration"
import { UserIdentity } from "@/components/ui/avatar"
import { Badge } from "@/components/ui/badge"
import { Skeleton } from "@/components/ui/skeleton"
import {
  RelativeDateTime,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import type { EventTrailResult, EventTrailTargetType } from "@/lib/gateway/client"

export const targetLabels: Partial<Record<EventTrailTargetType, string>> = {
  guardrail_connection: "Guardrail provider",
}

export function ResultBadge({ result }: { result: EventTrailResult }) {
  if (result === "succeeded") return <Badge variant="success">Succeeded</Badge>
  if (result === "denied") return <Badge variant="warning">Denied</Badge>
  return <Badge variant="destructive">Failed</Badge>
}

const time = "hidden w-40 @xl:table-cell"
const actor = "hidden w-56 @2xl:table-cell"
const resultColumn = "w-28"

/** Lists the Event Trail slice of one user or team, or its loading rows until `events` arrive. */
export function ActivityTable({
  events,
  label,
}: {
  events?: {
    id: string
    action: string
    actorName: string
    actorImage: string | null
    createdAt: string
    result: EventTrailResult
  }[]
  label: string
}) {
  if (events?.length === 0) return <AdministrationState kind="empty" title="No activity" />
  return (
    <div className="w-full min-w-0 border-b">
      <Table aria-label={label}>
        <TableHeader>
          <TableRow>
            <TableHead className={time}>Time</TableHead>
            <TableHead className={actor}>Actor</TableHead>
            <TableHead>Event</TableHead>
            <TableHead className={resultColumn}>Result</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {events
            ? events.map((event) => (
                <TableRow key={event.id}>
                  <TableCell className={time}>
                    <RelativeDateTime value={event.createdAt} />
                  </TableCell>
                  <TableCell className={`max-w-64 ${actor}`}>
                    <UserIdentity
                      image={event.actorImage}
                      name={event.actorName}
                      secondary={false}
                    />
                  </TableCell>
                  <TableCell>
                    <span className="block truncate font-mono text-sm">{event.action}</span>
                    <span className="mt-1 block truncate text-xs text-muted-foreground @2xl:hidden">
                      {event.actorName}
                      <span className="@xl:hidden">
                        {" · "}
                        <RelativeDateTime value={event.createdAt} />
                      </span>
                    </span>
                  </TableCell>
                  <TableCell className={resultColumn}>
                    <ResultBadge result={event.result} />
                  </TableCell>
                </TableRow>
              ))
            : Array.from({ length: 3 }, (_, index) => (
                <TableRow aria-hidden key={index}>
                  <TableCell className={time}>
                    <Skeleton className="h-4 w-24" />
                  </TableCell>
                  <TableCell className={`max-w-64 ${actor}`}>
                    <div className="flex items-center gap-2">
                      <Skeleton className="size-6 shrink-0 rounded-full" />
                      <Skeleton className="h-4 w-32" />
                    </div>
                  </TableCell>
                  <TableCell>
                    <Skeleton className="inline-block h-4 w-40 align-middle" />
                    <Skeleton className="mt-2 h-3 w-32 @2xl:hidden" />
                  </TableCell>
                  <TableCell className={resultColumn}>
                    <Skeleton className="h-5 w-20 rounded-4xl" />
                  </TableCell>
                </TableRow>
              ))}
        </TableBody>
      </Table>
    </div>
  )
}
