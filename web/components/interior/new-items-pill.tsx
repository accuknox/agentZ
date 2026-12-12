"use client"

import { useState, type ComponentProps } from "react"
import { ArrowDownIcon } from "lucide-react"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"

export function NewItemsPill({
  visible,
  latestId,
  scope,
  ...props
}: Omit<ComponentProps<typeof Button>, "children"> & {
  visible: boolean
  latestId: string | undefined
  scope: string
}) {
  const [seen, setSeen] = useState({ scope, latestId, unread: 0 })
  if (seen.scope !== scope || seen.latestId !== latestId || (!visible && seen.unread > 0)) {
    setSeen({
      scope,
      latestId,
      unread: visible && seen.scope === scope && seen.latestId !== undefined ? seen.unread + 1 : 0,
    })
  }
  const label =
    seen.unread > 0
      ? `${seen.unread} new ${seen.unread === 1 ? "message" : "messages"}. Scroll to latest message`
      : "Scroll to latest message"
  if (!visible) return null
  return (
    <div
      className={cn(
        "slide-in-from-bottom-1.5 animate-in duration-200 fade-in-0 zoom-in-95",
        props.className
      )}
      style={props.style}
    >
      <Button
        {...props}
        className="rounded-full bg-background/80 shadow-sm backdrop-blur-md"
        style={undefined}
        aria-label={label}
        title={label}
      >
        <ArrowDownIcon />
      </Button>
    </div>
  )
}
