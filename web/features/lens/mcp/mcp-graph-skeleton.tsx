import { Skeleton } from "@/components/ui/skeleton"

/**
 * McpGraphSkeleton preserves the graph canvas while its topology loads.
 */
export function McpGraphSkeleton() {
  return (
    <div className="relative flex min-h-0 flex-1 overflow-hidden border-y bg-sidebar">
      <div className="absolute inset-0 bg-[radial-gradient(circle,var(--color-sidebar-border)_1px,transparent_1px)] bg-size-[10px_10px] opacity-35" />
      <div className="relative flex flex-1 items-center justify-center overflow-hidden px-8">
        <div className="flex min-w-max items-center gap-8 sm:gap-14 lg:gap-24">
          <div className="flex w-32 flex-col items-center gap-3">
            <Skeleton className="size-20 rounded-full" />
            <Skeleton className="h-3 w-20" />
          </div>
          <Skeleton className="h-px w-16 rounded-none sm:w-24" />
          <div className="flex w-32 flex-col items-center gap-3">
            <Skeleton className="size-20 rounded-full" />
            <Skeleton className="h-3 w-24" />
          </div>
          <Skeleton className="h-px w-16 rounded-none sm:w-24" />
          <div className="flex w-32 flex-col items-center gap-3">
            <Skeleton className="size-20 rounded-full" />
            <Skeleton className="h-3 w-16" />
          </div>
        </div>
      </div>
      <div className="absolute bottom-[15px] left-[15px] flex flex-col gap-px rounded-md border bg-card p-1">
        <Skeleton className="size-[26px] rounded-md" />
        <Skeleton className="size-[26px] rounded-md" />
        <Skeleton className="size-[26px] rounded-md" />
      </div>
    </div>
  )
}
