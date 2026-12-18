import type { Dashboard, DashboardWidget, DashboardWidgetWidth } from "@/lib/gateway/client"
import { cn } from "@/lib/utils"
import { Skeleton } from "@/components/ui/skeleton"

const dashboardWidgetWidthClasses = {
  full: "col-span-12",
  half: "col-span-12 lg:col-span-6",
  third: "col-span-12 md:col-span-6 xl:col-span-4",
} satisfies Record<DashboardWidgetWidth, string>

export const dashboardGridClass = "grid grid-cols-12 gap-3 bg-muted/30 p-3 sm:gap-4 sm:p-4"

export function DashboardSkeleton({ dashboard }: { dashboard?: Dashboard }) {
  return (
    <div className="flex min-w-0 flex-1 flex-col" role="status">
      <span className="sr-only">Loading dashboard</span>
      <div className="flex min-h-14 flex-wrap items-center gap-2 border-b bg-background px-4 py-2 sm:px-6">
        <Skeleton className="h-8 w-48" />
        <Skeleton className="h-8 w-56" />
        <div className="ml-auto flex flex-wrap items-center gap-2">
          <Skeleton className="h-8 w-48" />
          <Skeleton className="size-7" />
        </div>
      </div>
      <div className={dashboardGridClass}>
        {dashboard?.widgets.map((widget) => (
          <DashboardWidgetFrame key={widget.name} widget={widget} />
        )) ?? <DashboardWidgetFrame />}
      </div>
    </div>
  )
}

export function DashboardWidgetFrame({
  widget,
  children,
  pending = true,
}: {
  widget?: DashboardWidget
  children?: React.ReactNode
  pending?: boolean
}) {
  return (
    <section
      aria-busy={pending}
      aria-label={widget?.title}
      className={cn(
        "flex h-80 min-w-0 flex-col overflow-hidden rounded-xl border bg-card text-card-foreground",
        widget?.kind !== "scatter" && "[content-visibility:auto]",
        dashboardWidgetWidthClasses[widget?.width ?? "full"]
      )}
    >
      <header
        className={cn(
          "flex h-12 shrink-0 items-center px-4",
          widget?.kind === "table" && "border-b"
        )}
      >
        <h2 className="truncate text-sm font-semibold" title={widget?.title}>
          {widget?.title ?? <Skeleton className="h-4 w-32" />}
        </h2>
      </header>
      <div
        className={cn(
          "min-h-0 min-w-0 flex-1 overflow-auto",
          widget?.kind !== "table" &&
            "px-4 pt-1 pb-4 [--chart-1:var(--success)] [--chart-3:var(--warning)]"
        )}
      >
        {children ??
          (widget?.kind === "table" ? (
            <DashboardTableSkeleton columnCount={widget.columns.length} />
          ) : (
            <DashboardWidgetBodySkeleton />
          ))}
      </div>
    </section>
  )
}

export function DashboardWidgetBodySkeleton() {
  return (
    <div aria-hidden="true" className="flex h-full flex-col gap-3">
      <div className="relative min-h-0 flex-1 overflow-hidden border-b border-l border-border/60">
        <div className="absolute inset-x-0 top-1/4 border-t border-border/45" />
        <div className="absolute inset-x-0 top-1/2 border-t border-border/45" />
        <div className="absolute inset-x-0 top-3/4 border-t border-border/45" />
        <svg
          className="absolute inset-0 h-full w-full animate-pulse text-muted"
          preserveAspectRatio="none"
          viewBox="0 0 100 100"
        >
          <path
            d="M0 82 C12 78 15 55 27 60 S43 72 53 46 S67 22 77 39 S90 31 100 16 L100 100 L0 100 Z"
            fill="currentColor"
            fillOpacity="0.35"
          />
          <path
            d="M0 82 C12 78 15 55 27 60 S43 72 53 46 S67 22 77 39 S90 31 100 16"
            fill="none"
            stroke="currentColor"
            strokeWidth="3"
            vectorEffect="non-scaling-stroke"
          />
        </svg>
      </div>
      <div className="flex justify-center gap-3">
        <Skeleton className="h-3 w-16" />
        <Skeleton className="h-3 w-20" />
      </div>
    </div>
  )
}

export function DashboardTableSkeleton({ columnCount }: { columnCount: number }) {
  return (
    <div aria-hidden="true" className="flex h-full min-w-0 flex-col overflow-hidden">
      <div className="flex h-9 shrink-0 border-b">
        {Array.from({ length: columnCount }, (_, column) => (
          <div className="flex min-w-32 flex-1 items-center px-4" key={column}>
            <Skeleton className="h-3 w-20" />
          </div>
        ))}
      </div>
      <div className="min-h-0 flex-1 overflow-hidden">
        {Array.from({ length: 5 }, (_, row) => (
          <div className="flex h-9 border-b" key={row}>
            {Array.from({ length: columnCount }, (_, column) => (
              <div className="flex min-w-32 flex-1 items-center px-4" key={column}>
                <Skeleton className={column % 2 === 0 ? "h-3 w-24" : "h-3 w-16"} />
              </div>
            ))}
          </div>
        ))}
      </div>
      <div className="flex h-11 shrink-0 items-center justify-end gap-2 px-2">
        <Skeleton className="h-7 w-20" />
        <Skeleton className="h-7 w-16" />
      </div>
    </div>
  )
}
