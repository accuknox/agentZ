import { Skeleton } from "@/components/ui/skeleton"
import { cn } from "@/lib/utils"
import { card } from "./graph"

export function GraphSkeleton({ run = false }: { run?: boolean }) {
  return (
    <div
      role="status"
      aria-label="Loading graph"
      className="absolute inset-0 overflow-hidden bg-sidebar motion-reduce:**:data-[slot=skeleton]:animate-none"
    >
      <div className="absolute inset-0 bg-[radial-gradient(circle,var(--color-sidebar-border)_1px,transparent_1px)] bg-size-[14px_14px] opacity-35" />
      <div className="flex h-full w-max min-w-full items-center justify-center px-8">
        {[0, 1, 2].map((index) => (
          <div key={index} className="flex items-center">
            {index ? (
              <div className={cn("h-px bg-muted-foreground/50", run ? "w-10" : "w-16")} />
            ) : null}
            <div className={cn("flex h-[64px] w-[232px] items-center gap-3 px-3", card(false))}>
              <Skeleton className="size-8 shrink-0" />
              <div className={cn("flex min-w-0 flex-1 flex-col", run && "gap-0.5")}>
                <div className="flex h-[22.5px] items-center gap-2">
                  <Skeleton className="h-4 w-24" />
                  <Skeleton className="ml-auto h-3 w-10" />
                </div>
                <div className="flex h-5 items-center">
                  <Skeleton className={cn("h-3", run ? "w-20" : "w-full")} />
                </div>
              </div>
            </div>
          </div>
        ))}
      </div>
      <div className="absolute bottom-[15px] left-[15px] flex flex-col gap-px overflow-hidden rounded-md border bg-card p-1">
        {[0, 1, 2].map((index) => (
          <Skeleton key={index} className="size-6.5" />
        ))}
      </div>
    </div>
  )
}
