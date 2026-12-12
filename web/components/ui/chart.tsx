"use client"

import * as React from "react"
import * as RechartsPrimitive from "recharts"

import { cn } from "@/lib/utils"

const INITIAL_DIMENSION = { width: 320, height: 200 } as const
export const chartTooltipStyle = {
  backgroundColor: "var(--popover)",
  borderColor: "var(--border)",
  borderRadius: "calc(var(--radius) * 1.4)",
  boxShadow: "0 10px 30px color-mix(in oklab, var(--foreground) 10%, transparent)",
  color: "var(--popover-foreground)",
  padding: "8px 10px",
} satisfies React.CSSProperties

function ChartContainer({
  className,
  children,
  initialDimension = INITIAL_DIMENSION,
  resizeDebounce = 0,
  ...props
}: React.ComponentProps<"div"> & {
  children: React.ComponentProps<typeof RechartsPrimitive.ResponsiveContainer>["children"]
  initialDimension?: {
    width: number
    height: number
  }
  resizeDebounce?: React.ComponentProps<typeof RechartsPrimitive.ResponsiveContainer>["debounce"]
}) {
  return (
    <div
      data-slot="chart"
      className={cn(
        "flex aspect-video justify-center text-xs [&_.recharts-cartesian-axis-tick_text]:fill-muted-foreground [&_.recharts-cartesian-grid_line[stroke='#ccc']]:stroke-border/50 [&_.recharts-curve.recharts-tooltip-cursor]:stroke-border [&_.recharts-dot[stroke='#fff']]:stroke-transparent [&_.recharts-layer]:outline-hidden [&_.recharts-polar-grid_[stroke='#ccc']]:stroke-border [&_.recharts-radial-bar-background-sector]:fill-muted [&_.recharts-rectangle.recharts-tooltip-cursor]:fill-muted [&_.recharts-reference-line_[stroke='#ccc']]:stroke-border [&_.recharts-sector]:outline-hidden [&_.recharts-sector[stroke='#fff']]:stroke-transparent [&_.recharts-surface]:outline-hidden",
        className
      )}
      {...props}
    >
      <RechartsPrimitive.ResponsiveContainer
        debounce={resizeDebounce}
        initialDimension={initialDimension}
      >
        {children}
      </RechartsPrimitive.ResponsiveContainer>
    </div>
  )
}

function ChartTooltip(props: React.ComponentProps<typeof RechartsPrimitive.Tooltip>) {
  return (
    <RechartsPrimitive.Tooltip
      contentStyle={chartTooltipStyle}
      itemStyle={{ color: "var(--popover-foreground)", paddingBlock: 0 }}
      labelStyle={{ marginBottom: 8 }}
      {...props}
    />
  )
}

function chartColorProperty(index: number): string {
  switch (index % 5) {
    case 0:
      return "--chart-2"
    case 1:
      return "--chart-4"
    case 2:
      return "--chart-1"
    case 3:
      return "--chart-3"
    default:
      return "--chart-5"
  }
}

export { ChartContainer, ChartTooltip, chartColorProperty }
