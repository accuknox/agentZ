import { Skeleton } from "@/components/ui/skeleton"

export function HistorySkeleton() {
  return (
    <div
      aria-hidden
      className="mx-auto flex w-[calc(100%-2rem)] max-w-3xl flex-col gap-4 pt-4 in-data-browser-beside:mr-4"
    >
      <div className="flex flex-col items-end gap-1">
        <div className="flex w-full items-end justify-end gap-2">
          <Skeleton className="h-12 w-2/3 max-w-[80%] rounded-2xl" />
          <Skeleton className="size-8 shrink-0 rounded-full" />
        </div>
        <div className="flex h-6 items-center pe-11">
          <Skeleton className="h-3 w-16" />
        </div>
      </div>
      <div>
        <div className="flex flex-col gap-2 px-1 py-0.5">
          <Skeleton className="h-4 w-full" />
          <Skeleton className="h-4 w-11/12" />
          <Skeleton className="h-4 w-2/3" />
        </div>
        <div className="mt-1.5 h-6" />
      </div>
    </div>
  )
}
