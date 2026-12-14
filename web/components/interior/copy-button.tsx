"use client"

import { useEffect, useRef, useState, type MouseEvent } from "react"
import { Check, Copy, X } from "lucide-react"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"

export function CopyButton({
  content,
  label = "Copy to clipboard",
}: {
  content: string
  label?: string
}) {
  const [status, setStatus] = useState<"idle" | "copied" | "error">("idle")
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null)

  useEffect(
    () => () => {
      if (timer.current) clearTimeout(timer.current)
    },
    []
  )

  async function copy(event: MouseEvent<HTMLButtonElement>) {
    const button = event.currentTarget
    if (timer.current) clearTimeout(timer.current)
    try {
      if (navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(content)
      } else {
        const input = document.createElement("textarea")
        input.value = content
        input.readOnly = true
        input.style.cssText = "position:fixed;opacity:0;inset:0;pointer-events:none"
        const host = button.closest('[role="dialog"]') ?? document.body
        host.appendChild(input)
        input.select()
        try {
          if (!document.execCommand("copy")) throw new Error("Clipboard access was rejected")
        } finally {
          input.remove()
          button.focus({ preventScroll: true })
        }
      }
      setStatus("copied")
    } catch {
      setStatus("error")
    }
    timer.current = setTimeout(() => setStatus("idle"), 2000)
  }

  const { Icon, message } = {
    idle: { Icon: Copy, message: label },
    copied: { Icon: Check, message: "Copied" },
    error: { Icon: X, message: "Copy failed. Try again." },
  }[status]

  return (
    <Button
      type="button"
      variant="ghost"
      size="icon"
      className="relative size-6"
      aria-label={label}
      title={message}
      onClick={copy}
    >
      <span className="grid size-4 place-items-center" aria-hidden="true">
        <span
          key={status}
          className={cn(
            "inline-flex",
            status !== "idle" && "animate-in duration-150 fade-in-0 zoom-in-75"
          )}
        >
          <Icon />
        </span>
      </span>
      <span role="status" className="sr-only">
        {status === "idle" ? "" : message}
      </span>
    </Button>
  )
}
