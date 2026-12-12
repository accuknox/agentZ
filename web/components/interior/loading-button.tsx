"use client"

import type { ComponentProps, ReactNode } from "react"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { cn } from "@/lib/utils"

const layer =
  "col-start-1 row-start-1 inline-flex items-center gap-1.5 transition-[opacity,translate] duration-120"

export function LoadingButton({
  pending,
  pendingLabel,
  children,
  disabled,
  "aria-busy": busy,
  ...props
}: Omit<ComponentProps<typeof Button>, "asChild"> & {
  pending: boolean
  pendingLabel?: ReactNode
}) {
  return (
    <Button {...props} disabled={disabled || pending} aria-busy={pending || busy || undefined}>
      <span className="grid place-items-center">
        <span className={cn(layer, pending && "-translate-y-0.75 opacity-0")} aria-hidden={pending}>
          {children}
        </span>
        <span
          className={cn(layer, !pending && "translate-y-0.75 opacity-0")}
          aria-hidden={!pending}
        >
          <Spinner />
          {pendingLabel ?? <span className="[&_svg]:hidden">{children}</span>}
        </span>
      </span>
    </Button>
  )
}
