import { Skeleton } from "@/components/ui/skeleton"

export function TeamFormSkeleton() {
  return (
    <div
      aria-label="Loading team"
      className="flex max-w-3xl flex-col gap-6 px-4 pb-6 md:px-6"
      role="status"
    >
      <div className="flex flex-col gap-5">
        {["w-10", "w-16", "w-12"].map((label) => (
          <div className="flex flex-col gap-2" key={label}>
            <div className="flex h-5 items-center">
              <Skeleton className={`h-3.5 ${label}`} />
            </div>
            <Skeleton className="h-8 w-full" />
          </div>
        ))}
      </div>
      <div className="flex flex-wrap justify-end gap-2">
        <Skeleton className="h-8 w-16" />
        <Skeleton className="h-8 w-30" />
      </div>
    </div>
  )
}
