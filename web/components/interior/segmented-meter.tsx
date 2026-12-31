import { cn } from "@/lib/utils"

export type MeterSegment = {
  label: string
  value: number
  colorClass: string
  displayValue?: number
}

export function SegmentedMeter({
  segments,
  format,
}: {
  segments: MeterSegment[]
  format: (value: number) => string
}) {
  return (
    <>
      <div aria-hidden className="flex h-1.5 overflow-hidden rounded-full bg-muted">
        {segments.map((segment) => (
          <span
            key={segment.label}
            className={segment.colorClass}
            style={{ flex: segment.value }}
          />
        ))}
      </div>
      <div className="mt-3 flex flex-wrap gap-x-6 gap-y-2 text-xs text-muted-foreground">
        {segments.map((segment) => (
          <span key={segment.label} className="flex min-w-0 items-center gap-1.5">
            <span className={cn("size-2 shrink-0 rounded-full", segment.colorClass)} />
            <span>
              {segment.label} {format(segment.displayValue ?? segment.value)}
            </span>
          </span>
        ))}
      </div>
    </>
  )
}
