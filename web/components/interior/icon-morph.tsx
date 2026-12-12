"use client"

import { cn } from "@/lib/utils"
import { useState, type ComponentProps } from "react"
import { Eye, EyeOff, Pause, Play } from "lucide-react"

export function IconMorph({
  active,
  preset,
  className,
  ...props
}: ComponentProps<"span"> & { active: boolean; preset: "visibility" | "playback" }) {
  const [initial] = useState(active)
  const Icon = preset === "visibility" ? (active ? EyeOff : Eye) : active ? Pause : Play
  return (
    <span {...props} aria-hidden="true" className={cn("inline-grid place-items-center", className)}>
      <span
        key={String(active)}
        className={cn(
          "inline-flex",
          active !== initial && "animate-in duration-150 fade-in-0 zoom-in-75"
        )}
      >
        <Icon />
      </span>
    </span>
  )
}
