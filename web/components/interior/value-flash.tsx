"use client"

import { useState, type ComponentProps } from "react"
import { cn } from "@/lib/utils"

export function ValueFlash({
  value,
  children,
  className,
  ...props
}: ComponentProps<"span"> & { value: number }) {
  const [previous, setPrevious] = useState({ value, direction: 0 })
  if (previous.value !== value) {
    setPrevious({ value, direction: Math.sign(value - previous.value) })
  }
  return (
    <span {...props} className={cn("inline-block", className)}>
      <span
        key={value}
        className={cn(
          "inline-block",
          previous.direction > 0 && "animate-in duration-200 fade-in-0 slide-in-from-bottom-[3px]",
          previous.direction < 0 && "animate-in duration-200 fade-in-0 slide-in-from-top-[3px]"
        )}
      >
        {children ?? value}
      </span>
    </span>
  )
}
