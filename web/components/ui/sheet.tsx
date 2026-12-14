"use client"

import * as React from "react"
import { Dialog as SheetPrimitive } from "radix-ui"
import { useModalFocusRestoration } from "@/components/ui/dialog"

import { cn } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { XIcon } from "lucide-react"

function Sheet(props: React.ComponentProps<typeof SheetPrimitive.Root>) {
  return <SheetPrimitive.Root data-slot="sheet" {...props} />
}

function SheetPortal({ ...props }: React.ComponentProps<typeof SheetPrimitive.Portal>) {
  return <SheetPrimitive.Portal data-slot="sheet-portal" {...props} />
}

function SheetOverlay({
  className,
  ...props
}: React.ComponentProps<typeof SheetPrimitive.Overlay>) {
  return (
    <SheetPrimitive.Overlay
      data-slot="sheet-overlay"
      className={cn(
        "fixed inset-0 z-50 bg-black/25 duration-150 data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0 supports-backdrop-filter:backdrop-blur-xs dark:bg-black/60",
        className
      )}
      {...props}
    />
  )
}

const sheetWidths = {
  default: "sm:w-3/4 sm:max-w-sm",
  half: "sm:w-[50vw]",
  md: "sm:w-140",
  lg: "sm:w-180",
  full: "",
}

// Placeholder sheets stand in while a lazy sheet loads. Suspense swaps the
// placeholder for the real sheet in one commit, so the real sheet must not
// animate in a second time.
let mountedPlaceholders = 0

function SheetContent({
  className,
  children,
  onOpenAutoFocus,
  onCloseAutoFocus,
  style,
  side = "right",
  size = "default",
  placeholder = false,
  ...props
}: React.ComponentProps<typeof SheetPrimitive.Content> & {
  side?: "right" | "bottom" | "left"
  size?: keyof typeof sheetWidths
  placeholder?: boolean
}) {
  const focus = useModalFocusRestoration({ onOpenAutoFocus, onCloseAutoFocus })
  const [replacesPlaceholder] = React.useState(() => !placeholder && mountedPlaceholders > 0)
  React.useLayoutEffect(() => {
    if (!placeholder) return
    mountedPlaceholders++
    return () => {
      mountedPlaceholders--
    }
  }, [placeholder])
  const enter = !replacesPlaceholder && "data-[state=open]:animate-in"
  return (
    <SheetPortal>
      <SheetOverlay className={enter || undefined} />
      <SheetPrimitive.Content
        {...focus}
        data-slot="sheet-content"
        // Nested modal menus must dismiss against this panel, not the backdrop beneath it.
        style={{ pointerEvents: "auto", ...style }}
        data-side={side}
        className={cn(
          "fixed z-50 flex max-w-[100vw] flex-col gap-4 overscroll-contain bg-popover bg-clip-padding text-sm text-popover-foreground shadow-lg duration-200 data-[side=bottom]:inset-x-0 data-[side=bottom]:bottom-0 data-[side=bottom]:h-auto data-[side=bottom]:border-t data-[side=bottom]:slide-in-from-bottom-6 data-[side=bottom]:slide-out-to-bottom-6 data-[side=left]:inset-y-0 data-[side=left]:left-0 data-[side=left]:h-full data-[side=left]:border-r data-[side=left]:slide-in-from-left-6 data-[side=left]:slide-out-to-left-6 data-[side=right]:inset-y-0 data-[side=right]:right-0 data-[side=right]:h-full data-[side=right]:border-l data-[side=right]:slide-in-from-right-6 data-[side=right]:slide-out-to-right-6 data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0",
          enter,
          (side === "left" || side === "right") && ["w-full", sheetWidths[size]],
          className
        )}
        {...props}
      >
        {children}
        <SheetPrimitive.Close data-slot="sheet-close" asChild>
          <Button
            type="button"
            variant="ghost"
            className="absolute top-3 right-3 z-10"
            size="icon-sm"
          >
            <XIcon aria-hidden="true" />
            <span className="sr-only">Close</span>
          </Button>
        </SheetPrimitive.Close>
      </SheetPrimitive.Content>
    </SheetPortal>
  )
}

function SheetHeader({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="sheet-header"
      className={cn("flex shrink-0 flex-col gap-0.5 border-b p-4", className, "pr-12")}
      {...props}
    />
  )
}

/** Scrolls between a pinned SheetHeader and SheetFooter; wrap both body and footer in a flex-1 form. */
function SheetBody({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="sheet-body"
      className={cn("min-h-0 flex-1 overflow-y-auto px-4 pb-4", className)}
      {...props}
    />
  )
}

function SheetFooter({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="sheet-footer"
      className={cn("mt-auto flex shrink-0 flex-col gap-2 border-t p-4", className)}
      {...props}
    />
  )
}

function SheetTitle({ className, ...props }: React.ComponentProps<typeof SheetPrimitive.Title>) {
  return (
    <SheetPrimitive.Title
      data-slot="sheet-title"
      className={cn("font-heading text-base font-medium text-foreground", className)}
      {...props}
    />
  )
}

function SheetDescription({
  className,
  ...props
}: React.ComponentProps<typeof SheetPrimitive.Description>) {
  return (
    <SheetPrimitive.Description
      data-slot="sheet-description"
      className={cn("text-sm text-muted-foreground", className)}
      {...props}
    />
  )
}

export { Sheet, SheetBody, SheetContent, SheetHeader, SheetFooter, SheetTitle, SheetDescription }
