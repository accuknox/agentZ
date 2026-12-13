import { Skeleton } from "@/components/ui/skeleton"

export function EventsChartSkeleton() {
  return (
    <section className="flex min-w-0 flex-col gap-2 px-4 py-3 sm:px-6">
      <div className="flex h-4 items-center justify-end">
        <Skeleton className="h-3 w-16" />
      </div>
      <div className="flex h-40 w-full flex-col pt-2 pr-2">
        <div className="flex min-h-0 flex-1 items-end gap-1.5 border-b border-border/50">
          {Array.from({ length: 25 }, (_, index) => (
            <Skeleton
              key={index}
              className="flex-1 rounded-b-none"
              style={{ height: `${20 + (index % 5) * 15}%` }}
            />
          ))}
        </div>
        <div className="flex h-8 shrink-0 items-center justify-between">
          {Array.from({ length: 5 }, (_, index) => (
            <Skeleton key={index} className="h-3 w-10" />
          ))}
        </div>
      </div>
    </section>
  )
}
