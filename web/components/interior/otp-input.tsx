"use client"

import { useState, type ComponentProps } from "react"
import { cn } from "@/lib/utils"

export function OtpInput({
  value,
  length = 6,
  alphanumeric = false,
  disabled,
  onChange,
  onSelect,
  className,
  ...props
}: Omit<ComponentProps<"input">, "value" | "type" | "maxLength"> & {
  value: string
  length?: number
  // Device user codes mix letters and digits and compare case-insensitively.
  // They are normalized to the uppercase form terminals print.
  alphanumeric?: boolean
}) {
  const [active, setActive] = useState(0)
  return (
    <div className={cn("group/otp relative flex h-8 gap-1.5", disabled && "opacity-50", className)}>
      <input
        {...props}
        disabled={disabled}
        value={value}
        type="text"
        inputMode={alphanumeric ? "text" : "numeric"}
        autoComplete={alphanumeric ? "off" : "one-time-code"}
        autoCapitalize={alphanumeric ? "characters" : undefined}
        spellCheck={false}
        className="absolute inset-0 z-10 size-full cursor-text opacity-0 disabled:cursor-not-allowed"
        onChange={(event) => {
          const raw = event.currentTarget.value
          const chars = alphanumeric
            ? raw.replace(/[^a-z0-9]/gi, "").toUpperCase()
            : raw.replace(/\D/g, "")
          event.currentTarget.value = chars.slice(0, length)
          setActive(event.currentTarget.selectionStart ?? 0)
          onChange?.(event)
        }}
        onSelect={(event) => {
          setActive(event.currentTarget.selectionStart ?? 0)
          onSelect?.(event)
        }}
      />
      <div aria-hidden="true" className="flex w-full gap-1.5">
        {Array.from({ length }, (_, index) => (
          <span
            key={index}
            data-invalid={props["aria-invalid"]}
            className={cn(
              "form-control relative flex h-8 min-w-0 flex-1 items-center justify-center rounded-lg border text-sm tabular-nums data-[invalid=true]:border-destructive",
              !disabled &&
                index === Math.min(active, length - 1) &&
                "group-focus-within/otp:border-primary group-focus-within/otp:shadow-[0_0_0_2px_color-mix(in_oklab,var(--primary)_15%,transparent)]"
            )}
          >
            <span
              key={value[index] ?? "empty"}
              className="animate-in duration-120 fade-in-0 slide-in-from-bottom-[3px]"
            >
              {value[index] ?? ""}
            </span>
          </span>
        ))}
      </div>
    </div>
  )
}
