import { Skeleton } from "@/components/ui/skeleton"

export const frame =
  "flex min-h-14 flex-col gap-3 border-b bg-background px-4 py-2 data-[pending=true]:opacity-70 sm:flex-row sm:items-center sm:px-6"
export const fields =
  "flex w-full min-w-0 flex-col gap-2 sm:w-auto sm:flex-row sm:flex-wrap sm:items-center"
export const subjectField = "h-8 w-full min-w-0 rounded-md sm:w-64"
export const secondaryField = "h-8 w-full min-w-0 rounded-md sm:w-72"
export const dateField = "h-8 w-full sm:w-58"

/** Holds the filter bar's geometry. `secondary` reserves the session or external app picker. */
export function LensFiltersSkeleton({ secondary = false }: { secondary?: boolean }) {
  return (
    <div className={frame}>
      <div className={fields}>
        <Skeleton className={subjectField} />
        {secondary ? <Skeleton className={secondaryField} /> : null}
        <Skeleton className={dateField} />
      </div>
    </div>
  )
}
