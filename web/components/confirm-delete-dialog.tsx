"use client"

import { useActionState, type ReactNode } from "react"
import { CircleAlert, Trash2 } from "lucide-react"
import { toast } from "sonner"
import { HoldToConfirm } from "@/components/interior/hold-to-confirm"
import { LoadingButton } from "@/components/interior/loading-button"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import type { FormState } from "@/data/types"

/**
 * ConfirmDeleteDialog runs a destructive form action behind a confirmation.
 * Without `confirm`, deleting needs a press-and-hold.
 */
export function ConfirmDeleteDialog({
  open,
  onOpenChange,
  title,
  description,
  action,
  success,
  fields = {},
  confirm,
  confirmLabel = "Hold to delete",
  disabled = false,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  title: ReactNode
  description: ReactNode
  action: (state: FormState, formData: FormData) => Promise<FormState>
  success: string
  fields?: Record<string, string>
  confirm?: ReactNode
  /** Names the press-and-hold action. */
  confirmLabel?: string
  disabled?: boolean
}) {
  const [state, formAction, pending] = useActionState(
    async (previous: FormState, formData: FormData) => {
      const result = await action(previous, formData)
      if (result.success) {
        toast.success(success)
        onOpenChange(false)
      }
      return result
    },
    {}
  )

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent {...(description == null && { "aria-describedby": undefined })}>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          {description != null && <DialogDescription>{description}</DialogDescription>}
        </DialogHeader>
        {state.error ? (
          <Alert variant="destructive">
            <CircleAlert aria-hidden="true" />
            <AlertDescription>{state.error.message}</AlertDescription>
          </Alert>
        ) : null}
        <DialogFooter>
          <DialogClose asChild>
            <Button type="button" variant="outline" disabled={pending}>
              Cancel
            </Button>
          </DialogClose>
          <form action={formAction}>
            {Object.entries(fields).map(([name, value]) => (
              <input key={name} type="hidden" name={name} value={value} />
            ))}
            {confirm ? (
              <LoadingButton pending={pending} type="submit" variant="destructive">
                {confirm}
              </LoadingButton>
            ) : (
              <HoldToConfirm
                pending={pending}
                type="submit"
                variant="destructive"
                disabled={pending || disabled}
              >
                <Trash2 />
                {confirmLabel}
              </HoldToConfirm>
            )}
          </form>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
