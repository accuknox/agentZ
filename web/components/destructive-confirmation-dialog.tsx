"use client"

import type { Route } from "next"
import dynamic from "next/dynamic"
import { useLayoutEffect, useState } from "react"
import type { DestructiveImpactItem } from "@/data/operations"
import { ShieldOffIcon, Trash2Icon } from "lucide-react"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"

const DestructiveConfirmationForm = dynamic(
  () =>
    import("@/components/destructive-confirmation-form").then(
      (module) => module.DestructiveConfirmationForm
    ),
  { loading: () => null }
)

export type DestructiveConfirmationProps = {
  action: (
    state: DestructiveConfirmationState,
    formData: FormData
  ) => Promise<DestructiveConfirmationState>
  fingerprint: string
  items: DestructiveImpactItem[]
  kind?: "delete" | "disable"
  onOpenChange?: (open: boolean) => void
  open?: boolean
  showTrigger?: boolean
  submitLabel: string
  successMessage: string
  title: string
}

export function DestructiveConfirmationDialog({
  kind = "delete",
  onOpenChange,
  open,
  showTrigger = true,
  title,
  ...form
}: DestructiveConfirmationProps) {
  const [internalOpen, setInternalOpen] = useState(false)
  useLayoutEffect(() => () => setInternalOpen(false), [])
  const Icon = kind === "disable" ? ShieldOffIcon : Trash2Icon

  const setOpen = (nextOpen: boolean) => {
    if (open === undefined) setInternalOpen(nextOpen)
    onOpenChange?.(nextOpen)
  }

  return (
    <Dialog onOpenChange={setOpen} open={open ?? internalOpen}>
      {showTrigger ? (
        <DialogTrigger asChild>
          <Button type="button" variant={kind === "disable" ? "outline" : "destructive"}>
            <Icon data-icon="inline-start" />
            {form.submitLabel}
          </Button>
        </DialogTrigger>
      ) : null}
      <DialogContent className="gap-4 sm:max-w-xl">
        <DialogHeader>
          <DialogTitle className="leading-snug break-words">{title}</DialogTitle>
          <DialogDescription>
            {kind === "disable"
              ? "Access is revoked immediately. You can restore this Membership later."
              : "This is permanent and cannot be undone."}
          </DialogDescription>
        </DialogHeader>
        <DestructiveConfirmationForm
          {...form}
          icon={Icon}
          kind={kind}
          onCancel={() => setOpen(false)}
        />
      </DialogContent>
    </Dialog>
  )
}

type DestructiveConfirmationState = {
  error?: string
  fingerprint?: string
  href?: Route
  items?: DestructiveImpactItem[]
}
