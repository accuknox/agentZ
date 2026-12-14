"use client"

import { LoadingButton } from "@/components/interior/loading-button"
import { HoldToConfirm } from "@/components/interior/hold-to-confirm"
import { startTransition, useActionState, useId } from "react"
import { useRouter } from "@bprogress/next/app"
import { Controller, useForm, useWatch } from "react-hook-form"
import { zodResolver } from "@hookform/resolvers/zod"
import { z } from "zod"
import { CircleAlert, type LucideIcon } from "lucide-react"
import { toast } from "sonner"
import { AlertDescription, AlertTitle, Alert } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { DialogFooter } from "@/components/ui/dialog"
import { Field, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import type { DestructiveConfirmationProps } from "@/components/destructive-confirmation-dialog"

export function DestructiveConfirmationForm({
  action,
  confirmation,
  fingerprint,
  icon: Icon,
  items,
  kind,
  onCancel,
  submitLabel,
  successMessage,
}: Pick<
  DestructiveConfirmationProps,
  "action" | "confirmation" | "fingerprint" | "items" | "submitLabel" | "successMessage"
> & {
  icon: LucideIcon
  kind: "delete" | "disable"
  onCancel: () => void
}) {
  const router = useRouter()
  const id = useId()
  const form = useForm<{ confirmation: string }>({
    resolver: zodResolver(
      z.object({
        confirmation: z.literal(confirmation, {
          error: `Type ${confirmation} exactly to confirm.`,
        }),
      })
    ),
    defaultValues: { confirmation: "" },
  })
  const value = useWatch({ control: form.control, name: "confirmation" })
  const [state, formAction, pending] = useActionState<
    Awaited<ReturnType<DestructiveConfirmationProps["action"]>>,
    FormData
  >(async (state, formData) => {
    const result = await action(state, formData)
    if (result.href) {
      toast.success(successMessage)
      router.push(result.href)
    }
    return result
  }, {})
  const impact = Object.entries(Object.groupBy(state.items ?? items, ({ group }) => group))

  return (
    <form
      noValidate
      className="contents"
      onSubmit={form.handleSubmit((values) => {
        const formData = new FormData()
        formData.set("confirmation", values.confirmation)
        formData.set("fingerprint", state.fingerprint ?? fingerprint)
        startTransition(() => formAction(formData))
      })}
    >
      {state.error ? (
        <Alert variant="destructive">
          <CircleAlert aria-hidden="true" />
          <AlertTitle>
            {kind === "disable" ? "Membership was not disabled" : "Deletion failed"}
          </AlertTitle>
          <AlertDescription>{state.error}</AlertDescription>
        </Alert>
      ) : null}
      {impact.length ? (
        <div className="max-h-72 space-y-3 overflow-y-auto rounded-md border p-3 text-sm">
          {impact.map(([group, groupItems = []]) => (
            <section key={group} aria-label={group}>
              <h3 className="text-xs font-medium text-muted-foreground">
                {group} · {groupItems.length}
              </h3>
              <ul className="mt-1 space-y-1.5">
                {groupItems.map((item) => (
                  <li key={item.id}>
                    <p className="font-medium">{item.label}</p>
                    <p className="text-xs text-muted-foreground">{item.detail}</p>
                  </li>
                ))}
              </ul>
            </section>
          ))}
        </div>
      ) : null}
      <FieldGroup>
        <Controller
          name="confirmation"
          control={form.control}
          render={({ field, fieldState }) => (
            <Field data-invalid={fieldState.invalid}>
              <FieldLabel htmlFor={id} required>
                Type <span className="font-mono">{confirmation}</span> to confirm
              </FieldLabel>
              <Input
                {...field}
                aria-label={`Type ${confirmation} to confirm`}
                autoComplete="off"
                autoFocus
                id={id}
                required
                disabled={pending}
                aria-invalid={fieldState.invalid}
                aria-describedby={fieldState.invalid ? `${id}-error` : undefined}
              />
              <FieldError id={`${id}-error`} errors={[fieldState.error]} />
            </Field>
          )}
        />
      </FieldGroup>

      <DialogFooter>
        <Button onClick={onCancel} type="button" variant="outline">
          Cancel
        </Button>
        {kind === "delete" ? (
          <HoldToConfirm
            pending={pending}
            disabled={value !== confirmation}
            type="submit"
            variant="destructive"
          >
            <Icon data-icon="inline-start" />
            Hold to {submitLabel.toLowerCase()}
          </HoldToConfirm>
        ) : (
          <LoadingButton
            pending={pending}
            type="submit"
            variant="destructive"
            disabled={value !== confirmation}
          >
            <Icon data-icon="inline-start" />
            {pending ? "Disabling..." : submitLabel}
          </LoadingButton>
        )}
      </DialogFooter>
    </form>
  )
}
