import { CircleAlert, Info } from "lucide-react"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { RelativeDateTime } from "@/components/ui/table"
import { formatTimestamp } from "@/lib/format"
import type { CapturedContentGap, ObservabilityGap } from "@/lib/gateway/client"

/** Explains content that could not be loaded beside what could. */
export function ContentGapNotice({
  gap,
  onRetry,
}: {
  gap: CapturedContentGap
  onRetry?: () => void
}) {
  const permanent = gap.code === "expired" || gap.code === "missing"
  const retryable = gap.code === "offline" || gap.code === "unavailable"
  return (
    <Alert variant={permanent ? "info" : "warning"}>
      {permanent ? <Info aria-hidden="true" /> : <CircleAlert aria-hidden="true" />}
      <AlertDescription>
        <p>{gap.message}</p>
        {gap.synced_at ? (
          <p>
            Last synced <RelativeDateTime value={gap.synced_at} />
          </p>
        ) : null}
        {retryable && onRetry ? (
          <Button variant="link" size="sm" className="px-0" onClick={onRetry}>
            Retry
          </Button>
        ) : null}
      </AlertDescription>
    </Alert>
  )
}

/** Keeps dropped activity from reading as no activity. */
export function ActivityGapNotice({ gap }: { gap: ObservabilityGap }) {
  const listed = gap.intervals.reduce((sum, interval) => sum + interval.dropped, 0)
  const earlier = gap.dropped - listed
  return (
    <Alert variant="warning">
      <CircleAlert aria-hidden="true" />
      <AlertTitle>Some activity is missing</AlertTitle>
      <AlertDescription>
        <p>Your cluster ran out of room and did not keep {events(gap.dropped)}.</p>
        <ul className="list-disc pl-5">
          {gap.intervals.map((interval) => (
            <li key={`${interval.started_at}:${interval.ended_at}`}>
              {formatTimestamp(interval.started_at)} to {formatTimestamp(interval.ended_at)}:{" "}
              {events(interval.dropped)}
            </li>
          ))}
          {earlier > 0 ? <li>Earlier: {events(earlier)}</li> : null}
        </ul>
      </AlertDescription>
    </Alert>
  )
}

function events(count: number) {
  return `${count.toLocaleString("en-US")} ${count === 1 ? "event" : "events"}`
}
