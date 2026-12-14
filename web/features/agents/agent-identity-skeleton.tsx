import { Skeleton } from "@/components/ui/skeleton"

export function AgentIdentitySkeleton() {
  return (
    <div className="flex min-w-0 items-center gap-2">
      <Skeleton className="size-6 shrink-0 rounded-full" />
      <div className="flex min-w-0 flex-col gap-1">
        <Skeleton className="h-4 w-24" />
        <Skeleton className="h-3 w-36" />
      </div>
    </div>
  )
}
