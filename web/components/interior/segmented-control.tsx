"use client"

import { useRef, type ReactNode } from "react"
import { cn } from "@/lib/utils"

type Option<T extends string> = { value: T; label: ReactNode }

export function SegmentedControl<T extends string>({
  options,
  value,
  onValueChange,
  label,
  disabled = false,
  className,
}: {
  options: readonly Option<T>[]
  value: T
  onValueChange: (value: T) => void
  label: string
  disabled?: boolean
  className?: string
}) {
  const buttons = useRef(new Map<T, HTMLButtonElement>())
  return (
    <div
      role="radiogroup"
      aria-label={label}
      className={cn("inline-flex h-8 items-center rounded-lg bg-muted p-[3px]", className)}
    >
      {options.map((option) => (
        <button
          key={option.value}
          type="button"
          role="radio"
          aria-checked={value === option.value}
          aria-disabled={disabled || undefined}
          tabIndex={value === option.value ? 0 : -1}
          ref={(node) => {
            if (node) buttons.current.set(option.value, node)
            else buttons.current.delete(option.value)
          }}
          onClick={() => {
            if (!disabled) onValueChange(option.value)
          }}
          onKeyDown={(event) => {
            if (disabled) return
            if (!["ArrowLeft", "ArrowRight", "Home", "End"].includes(event.key)) return
            event.preventDefault()
            const current = options.findIndex((item) => item.value === option.value)
            let next = options.at(0)
            if (event.key === "End") next = options.at(-1)
            if (event.key === "ArrowRight") next = options.at((current + 1) % options.length)
            if (event.key === "ArrowLeft")
              next = options.at((current - 1 + options.length) % options.length)
            if (next) {
              onValueChange(next.value)
              buttons.current.get(next.value)?.focus()
            }
          }}
          className={cn(
            "inline-flex h-[calc(100%-1px)] min-w-max flex-1 items-center justify-center gap-1.5 rounded-md border border-transparent px-2.5 py-0.5 text-sm font-medium whitespace-nowrap text-muted-foreground transition-[background-color,color,box-shadow] outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background aria-disabled:pointer-events-none aria-disabled:opacity-50 [&_svg]:size-4 [&_svg]:shrink-0",
            value === option.value
              ? "bg-background text-foreground shadow-sm dark:border-input dark:bg-input/50"
              : "hover:bg-background/70 hover:text-foreground"
          )}
        >
          {option.label}
        </button>
      ))}
    </div>
  )
}
