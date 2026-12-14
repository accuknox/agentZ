"use client"

import type { ComponentProps } from "react"
import { Progress as Primitive } from "radix-ui"
import { cn } from "@/lib/utils"

export function Progress({
  className,
  value,
  max = 100,
  ...props
}: ComponentProps<typeof Primitive.Root>) {
  const fraction = value == null ? 0 : Math.max(0, Math.min(1, value / max))
  return (
    <Primitive.Root
      {...props}
      value={value}
      max={max}
      data-slot="progress"
      className={cn(
        "relative flex h-1 w-full items-center overflow-x-hidden rounded-full bg-muted",
        className
      )}
    >
      <div
        data-slot="progress-indicator"
        className="size-full flex-1 bg-primary transition-transform duration-300 ease-out"
        style={{ transform: `translateX(${fraction * 100 - 100}%)` }}
      />
    </Primitive.Root>
  )
}
