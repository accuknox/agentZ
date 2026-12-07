"use client"

import { useTransition } from "react"
import { useRouter } from "next/navigation"
import Link from "next/link"
import { Calendar, CircleAlert, CloudOff, RefreshCw, ShieldQuestion } from "lucide-react"
import type { Error as GatewayError } from "@/lib/gateway/client"
import { cn } from "@/lib/utils"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { StateIllustration } from "@/components/state-illustration"

/** RequestError keeps recoverable failures beside the content they affect. */
export function RequestError({
  title,
  error,
  description,
  onRetry,
  className,
  compact = false,
  resetFilters = false,
}: {
  title: string
  error?: GatewayError
  description?: string
  onRetry?: () => void | Promise<void>
  className?: string
  compact?: boolean
  resetFilters?: boolean
}) {
  const router = useRouter()
  const [pending, startTransition] = useTransition()

  return (
    <Alert
      className={cn(
        !compact &&
          "flex min-h-64 flex-1 flex-col items-center justify-center gap-3 px-6 py-10 text-center text-foreground",
        className
      )}
      variant="destructive"
      role="alert"
    >
      {compact ? <CircleAlert aria-hidden="true" /> : <RequestErrorArt code={error?.code} />}
      <AlertTitle className={compact ? undefined : "text-lg font-semibold tracking-tight"}>
        {title}
      </AlertTitle>
      <AlertDescription className={!compact ? "flex max-w-md flex-col items-center" : undefined}>
        {error?.message ? <p>{error.message}</p> : null}
        {error?.errors?.length ? (
          <ul className="list-inside list-disc text-muted-foreground">
            {error.errors.map((issue, index) => (
              <li key={`${issue.field}:${index}`}>{issue.message}</li>
            ))}
          </ul>
        ) : null}
        {description ? <p className="max-w-sm text-muted-foreground">{description}</p> : null}
      </AlertDescription>
      {resetFilters ? (
        <Button asChild variant="outline">
          <Link href="?">Reset filters</Link>
        </Button>
      ) : (
        <Button
          disabled={pending}
          onClick={() =>
            startTransition(async () => {
              if (onRetry) return onRetry()
              router.refresh()
            })
          }
          size="sm"
          type="button"
          variant="outline"
        >
          <RefreshCw
            data-icon="inline-start"
            aria-hidden="true"
            className={pending ? "motion-safe:animate-spin" : undefined}
          />
          {pending ? "Retrying..." : "Try again"}
        </Button>
      )}
    </Alert>
  )
}

function RequestErrorArt({ code }: { code?: string }) {
  const denied = code === "forbidden" || code === "unauthorized"
  const Icon =
    code === "invalid_time_range"
      ? Calendar
      : denied
        ? ShieldQuestion
        : code === "invalid_request"
          ? CircleAlert
          : CloudOff

  return (
    <StateIllustration badge="!">
      <div className="relative grid size-20 rotate-6 place-items-center rounded-2xl bg-background shadow-sm ring-1 ring-border">
        <Icon className="size-10 stroke-[1.5] text-muted-foreground">
          {code === "invalid_time_range" ? (
            <g>
              <circle cx="8" cy="13" r="0.75" fill="currentColor" stroke="none" />
              <circle cx="16" cy="13" r="0.75" fill="currentColor" stroke="none" />
              <path d="M10 18q2 -2 4 0" />
            </g>
          ) : null}
        </Icon>
      </div>
    </StateIllustration>
  )
}
